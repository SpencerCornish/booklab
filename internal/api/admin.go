package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/bcrypt"

	"github.com/spencercornish/booklab/internal/config"
	"github.com/spencercornish/booklab/internal/db"
	emailsvc "github.com/spencercornish/booklab/internal/email"
	stripesvc "github.com/spencercornish/booklab/internal/stripe"
)

const (
	loginRateLimitWindow = 15 * time.Minute
	loginRateLimitMax    = 10
)

// dummyPasswordHash is compared against when the username does not exist, so an
// unknown username costs the same bcrypt work as a wrong password and response
// timing cannot reveal which admin usernames exist.
var dummyPasswordHash, _ = bcrypt.GenerateFromPassword([]byte("booklab-dummy-password"), bcrypt.DefaultCost)

func (s *Server) handleAdminLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !s.readJSONRequest(w, r, &req) {
		return
	}

	ctx := r.Context()
	since := time.Now().Add(-loginRateLimitWindow)
	ip := s.clientIP(r)

	// Record the attempt as failed before counting, so concurrent requests see each other
	// and a burst cannot all pass the check while the first ones are still in bcrypt.
	attemptID, err := s.queries.RecordLoginAttempt(ctx, req.Username, ip, false)
	if err != nil {
		s.writeError(w, r, http.StatusInternalServerError, "login failed", err)
		return
	}
	ipFails, err := s.queries.CountRecentFailedLoginAttemptsByIP(ctx, ip, since)
	if err != nil {
		s.writeError(w, r, http.StatusInternalServerError, "login failed", err)
		return
	}
	userFails, err := s.queries.CountRecentFailedLoginAttemptsByUsername(ctx, req.Username, since)
	if err != nil {
		s.writeError(w, r, http.StatusInternalServerError, "login failed", err)
		return
	}
	// The counts include this attempt.
	if ipFails > loginRateLimitMax || userFails > loginRateLimitMax {
		_ = s.queries.DeleteLoginAttempt(ctx, attemptID)
		s.writeError(w, r, http.StatusTooManyRequests, "too many failed login attempts, try again later", nil)
		return
	}

	user, err := s.queries.GetAdminByUsername(ctx, req.Username)
	if err != nil {
		if err == pgx.ErrNoRows {
			_ = bcrypt.CompareHashAndPassword(dummyPasswordHash, []byte(req.Password))
			s.writeError(w, r, http.StatusUnauthorized, "invalid credentials", nil)
			return
		}
		s.writeError(w, r, http.StatusInternalServerError, "login failed", err)
		return
	}

	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(req.Password)); err != nil {
		s.writeError(w, r, http.StatusUnauthorized, "invalid credentials", nil)
		return
	}

	if err := s.queries.MarkLoginAttemptSucceeded(ctx, attemptID); err != nil {
		s.writeError(w, r, http.StatusInternalServerError, "login failed", err)
		return
	}

	token, err := s.newAdminSession(ctx, user.Username)
	if err != nil {
		s.writeError(w, r, http.StatusInternalServerError, "login failed", err)
		return
	}
	setSessionCookie(w, token)
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleAdminLogout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie("booklab_session"); err == nil && cookie.Value != "" {
		_ = s.queries.DeleteAdminSession(r.Context(), cookie.Value)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     "booklab_session",
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
	w.WriteHeader(http.StatusNoContent)
}

func adminUserToMap(u *db.AdminUserPublic) map[string]any {
	return map[string]any{
		"id":         u.ID,
		"username":   u.Username,
		"created_at": u.CreatedAt,
	}
}

func (s *Server) handleAdminListUsers(w http.ResponseWriter, r *http.Request) {
	currentUsername, ok := adminUsernameFromContext(r.Context())
	if !ok {
		s.writeError(w, r, http.StatusUnauthorized, "authentication required", nil)
		return
	}

	users, err := s.queries.ListAdminUsers(r.Context())
	if err != nil {
		s.writeError(w, r, http.StatusInternalServerError, "failed to list users", err)
		return
	}

	result := make([]map[string]any, len(users))
	for i, u := range users {
		result[i] = adminUserToMap(u)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"users":            result,
		"current_username": currentUsername,
	})
}

func (s *Server) handleAdminCreateUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !s.readJSONRequest(w, r, &req) {
		return
	}

	username := strings.TrimSpace(req.Username)
	if username == "" {
		s.writeError(w, r, http.StatusBadRequest, "username is required", nil)
		return
	}
	if len(req.Password) < config.MinAdminPasswordLength {
		s.writeError(w, r, http.StatusBadRequest, fmt.Sprintf("password must be at least %d characters", config.MinAdminPasswordLength), nil)
		return
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		s.writeError(w, r, http.StatusInternalServerError, "failed to create user", err)
		return
	}

	user, err := s.queries.CreateAdminUser(r.Context(), username, string(hash))
	if err != nil {
		if isUniqueViolation(err) {
			s.writeError(w, r, http.StatusConflict, "username already exists", err)
			return
		}
		s.writeError(w, r, http.StatusInternalServerError, "failed to create user", err)
		return
	}

	writeJSON(w, http.StatusCreated, adminUserToMap(&db.AdminUserPublic{
		ID:        user.ID,
		Username:  user.Username,
		CreatedAt: user.CreatedAt,
	}))
}

func (s *Server) handleAdminDeleteUser(w http.ResponseWriter, r *http.Request) {
	currentUsername, ok := adminUsernameFromContext(r.Context())
	if !ok {
		s.writeError(w, r, http.StatusUnauthorized, "authentication required", nil)
		return
	}

	target := chi.URLParam(r, "username")
	if target == "" {
		s.writeError(w, r, http.StatusBadRequest, "username is required", nil)
		return
	}
	if target == currentUsername {
		s.writeError(w, r, http.StatusBadRequest, "cannot delete your own account", nil)
		return
	}

	if err := s.queries.DeleteAdminUser(r.Context(), target); err != nil {
		switch {
		case errors.Is(err, db.ErrLastAdminUser):
			s.writeError(w, r, http.StatusBadRequest, "cannot delete the last admin user", nil)
		case errors.Is(err, pgx.ErrNoRows):
			s.writeError(w, r, http.StatusNotFound, "user not found", err)
		default:
			s.writeError(w, r, http.StatusInternalServerError, "failed to delete user", err)
		}
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAdminChangePassword(w http.ResponseWriter, r *http.Request) {
	currentUsername, ok := adminUsernameFromContext(r.Context())
	if !ok {
		s.writeError(w, r, http.StatusUnauthorized, "authentication required", nil)
		return
	}

	var req struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if !s.readJSONRequest(w, r, &req) {
		return
	}

	if req.CurrentPassword == "" {
		s.writeError(w, r, http.StatusBadRequest, "current_password is required", nil)
		return
	}
	if len(req.NewPassword) < config.MinAdminPasswordLength {
		s.writeError(w, r, http.StatusBadRequest, fmt.Sprintf("new_password must be at least %d characters", config.MinAdminPasswordLength), nil)
		return
	}

	user, err := s.queries.GetAdminByUsername(r.Context(), currentUsername)
	if err != nil {
		if err == pgx.ErrNoRows {
			s.writeError(w, r, http.StatusUnauthorized, "authentication required", err)
			return
		}
		s.writeError(w, r, http.StatusInternalServerError, "failed to change password", err)
		return
	}

	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(req.CurrentPassword)); err != nil {
		s.writeError(w, r, http.StatusUnauthorized, "current password is incorrect", nil)
		return
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(req.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		s.writeError(w, r, http.StatusInternalServerError, "failed to change password", err)
		return
	}

	if err := s.queries.UpdateAdminUserPassword(r.Context(), currentUsername, string(hash)); err != nil {
		s.writeError(w, r, http.StatusInternalServerError, "failed to change password", err)
		return
	}

	// Revoke every existing session for this user so a stolen/old cookie cannot
	// outlive the password change, then issue a fresh session for the caller so
	// they remain logged in.
	if err := s.queries.DeleteAdminSessionsByUsername(r.Context(), currentUsername); err != nil {
		s.writeError(w, r, http.StatusInternalServerError, "failed to change password", err)
		return
	}
	token, err := s.newAdminSession(r.Context(), currentUsername)
	if err != nil {
		s.writeError(w, r, http.StatusInternalServerError, "failed to change password", err)
		return
	}
	setSessionCookie(w, token)

	w.WriteHeader(http.StatusNoContent)
}

// validBookingStatuses mirrors the booking_status enum (001/003 migrations).
// Query params and JSON bodies carrying status strings are validated against
// it so bad input is a 400 instead of a Postgres enum-cast error (500).
var validBookingStatuses = map[db.BookingStatus]bool{
	db.BookingStatusConfirmed: true,
	db.BookingStatusCancelled: true,
	db.BookingStatusCompleted: true,
	db.BookingStatusCharging:  true,
	db.BookingStatusCharged:   true,
}

func (s *Server) handleAdminListBookings(w http.ResponseWriter, r *http.Request) {
	params := db.ListBookingsParams{}

	if d := r.URL.Query().Get("date"); d != "" {
		t, err := time.Parse("2006-01-02", d)
		if err != nil {
			s.writeError(w, r, http.StatusBadRequest, "invalid date format", err)
			return
		}
		params.Date = &t
	}
	if st := r.URL.Query().Get("status"); st != "" {
		status := db.BookingStatus(st)
		if !validBookingStatuses[status] {
			s.writeError(w, r, http.StatusBadRequest, "invalid status filter", nil)
			return
		}
		params.Status = &status
	}

	bookings, err := s.queries.ListBookings(r.Context(), params)
	if err != nil {
		s.writeError(w, r, http.StatusInternalServerError, "failed to list bookings", err)
		return
	}

	result := make([]map[string]any, len(bookings))
	for i, b := range bookings {
		result[i] = bookingToAdmin(b)
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleAdminUpdateBooking(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		s.writeError(w, r, http.StatusBadRequest, "invalid booking id", err)
		return
	}

	var req struct {
		EndTime *time.Time        `json:"end_time"`
		Status  *db.BookingStatus `json:"status"`
	}
	if !s.readJSONRequest(w, r, &req) {
		return
	}

	var booking *db.Booking
	if req.EndTime != nil {
		booking, err = s.queries.UpdateBookingEndTime(r.Context(), id, *req.EndTime)
	} else if req.Status != nil {
		if !validBookingStatuses[*req.Status] {
			s.writeError(w, r, http.StatusBadRequest, "invalid status", nil)
			return
		}
		if *req.Status == db.BookingStatusCompleted {
			existing, gerr := s.queries.GetBookingByID(r.Context(), id)
			if gerr != nil {
				if gerr == pgx.ErrNoRows {
					s.writeError(w, r, http.StatusNotFound, "booking not found", gerr)
					return
				}
				s.writeError(w, r, http.StatusInternalServerError, "failed to load booking", gerr)
				return
			}
			// Free secret-link bookings have no payment method by design;
			// only paid bookings require one on file before completing.
			if !existing.ViaSecretLink &&
				(existing.StripePaymentMethodID == nil || *existing.StripePaymentMethodID == "") {
				s.writeError(w, r, http.StatusBadRequest, "cannot mark booking completed without a payment method on file", nil)
				return
			}
		}
		booking, err = s.queries.UpdateBookingStatus(r.Context(), id, *req.Status)
	} else {
		s.writeError(w, r, http.StatusBadRequest, "no fields to update", nil)
		return
	}

	if err != nil {
		if err == pgx.ErrNoRows {
			s.writeError(w, r, http.StatusNotFound, "booking not found", err)
			return
		}
		s.writeError(w, r, http.StatusInternalServerError, "failed to update booking", err)
		return
	}

	// Send staff completion notification when a booking is marked done.
	// Secret-link bookings send no email at any point in their lifecycle.
	if req.Status != nil && *req.Status == db.BookingStatusCompleted && !booking.ViaSecretLink {
		go func() {
			settings, err := s.queries.GetSettings(context.Background())
			if err != nil || settings.NotificationEmails == "" {
				return
			}
			hours := int32(booking.EndTime.Sub(booking.StartTime).Hours())
			if hours < 1 {
				hours = 1
			}
			autoAmount := hours * settings.HourlyRateCents
			staffData := emailsvc.StaffCompletionData{
				ResourceName:    settings.ResourceName,
				BookerName:      booking.Name,
				BookerEmail:     booking.Email,
				StartTime:       booking.StartTime,
				EndTime:         booking.EndTime,
				AutoAmountCents: autoAmount,
				AutoChargeAt:    time.Now().Add(time.Duration(settings.AutoChargeDelayMinutes) * time.Minute),
				AdminURL:        s.cfg.AppURL + "/admin/bookings",
				Timezone:        settings.Timezone,
			}
			for _, addr := range splitEmails(settings.NotificationEmails) {
				if err := s.email.SendStaffCompletion(addr, staffData); err != nil {
					s.logger.Error("staff completion email failed", "booking_id", booking.ID, "recipient", addr, "error", err)
				}
			}
		}()
	}

	writeJSON(w, http.StatusOK, bookingToAdmin(booking))
}

// $200 is a safe max for now
const maxChargeAmountCents int32 = 20_000

func (s *Server) handleAdminChargeBooking(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		s.writeError(w, r, http.StatusBadRequest, "invalid booking id", err)
		return
	}

	var req struct {
		AmountCents *int32 `json:"amount_cents"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		s.writeError(w, r, http.StatusBadRequest, "invalid request body", err)
		return
	}

	// Free bookings (secret link, or any booking with no payment method) have
	// nothing to charge: reject before claiming so the row is never left in
	// the charging state, and before any pointer dereference that would panic.
	existing, err := s.queries.GetBookingByID(r.Context(), id)
	if err != nil {
		if err == pgx.ErrNoRows {
			s.writeError(w, r, http.StatusNotFound, "booking not found", err)
			return
		}
		s.writeError(w, r, http.StatusInternalServerError, "failed to load booking", err)
		return
	}
	if existing.ViaSecretLink || existing.StripePaymentMethodID == nil {
		s.writeError(w, r, http.StatusBadRequest, "free studio booking cannot be charged", nil)
		return
	}

	booking, err := s.queries.ClaimBookingForCharge(r.Context(), id)
	if err != nil {
		if err == pgx.ErrNoRows {
			if _, gerr := s.queries.GetBookingByID(r.Context(), id); gerr == pgx.ErrNoRows {
				s.writeError(w, r, http.StatusNotFound, "booking not found", gerr)
				return
			}
			s.writeError(w, r, http.StatusConflict, "booking cannot be charged (already charged, in progress, or not eligible)", nil)
			return
		}
		s.writeError(w, r, http.StatusInternalServerError, "failed to claim booking for charge", err)
		return
	}

	settings, err := s.queries.GetSettings(r.Context())
	if err != nil {
		_ = s.queries.RevertBookingFromChargingToCompleted(r.Context(), id, "internal: failed to load settings", false)
		s.writeError(w, r, http.StatusInternalServerError, "failed to load settings", err)
		return
	}

	var amountCents int32
	if req.AmountCents != nil {
		if *req.AmountCents <= 0 || *req.AmountCents > maxChargeAmountCents {
			_ = s.queries.RevertBookingFromChargingToCompleted(r.Context(), id, "internal: invalid amount_cents provided", false)
			s.writeError(w, r, http.StatusBadRequest, "invalid amount_cents", nil)
			return
		}
		amountCents = *req.AmountCents
	} else {
		hours := int32(booking.EndTime.Sub(booking.StartTime).Hours())
		if hours < 1 {
			hours = 1
		}
		amountCents = hours * settings.HourlyRateCents
		if amountCents <= 0 || amountCents > maxChargeAmountCents {
			_ = s.queries.RevertBookingFromChargingToCompleted(r.Context(), id, "internal: computed charge amount is out of allowed range", false)
			s.writeError(w, r, http.StatusBadRequest, "computed charge amount is out of allowed range", nil)
			return
		}
	}

	piID, receiptURL, err := s.stripe.ChargePaymentMethod(*booking.StripePaymentMethodID, int64(amountCents), settings.Currency,
		stripesvc.ChargeDescription(settings.ResourceName, booking.StartTime), *booking.ChargeIdempotencyKey)
	if err != nil {
		_ = s.queries.RevertBookingFromChargingToCompleted(r.Context(), id, err.Error(), stripesvc.IsDefiniteFailure(err))
		s.logger.Error("admin charge stripe failed", "booking_id", id, "email", booking.Email, "error", err)
		go func(chargeErr string) {
			failureData := emailsvc.StaffChargeFailureData{
				ResourceName:   settings.ResourceName,
				BookerName:     booking.Name,
				BookerEmail:    booking.Email,
				StartTime:      booking.StartTime,
				EndTime:        booking.EndTime,
				AmountCents:    amountCents,
				ChargeAttempts: booking.ChargeAttempts + 1,
				ErrorMessage:   chargeErr,
				Source:         "manual",
				AdminURL:       s.cfg.AppURL + "/admin/bookings",
				Timezone:       settings.Timezone,
			}
			for _, addr := range splitEmails(settings.NotificationEmails) {
				if emailErr := s.email.SendStaffChargeFailure(addr, failureData); emailErr != nil {
					s.logger.Error("admin send charge failure email failed", "booking_id", id, "recipient", addr, "error", emailErr)
				}
			}
		}(err.Error())
		s.writeError(w, r, http.StatusInternalServerError, "payment failed", err)
		return
	}

	updated, err := s.queries.UpdateBookingCharged(r.Context(), id, piID, receiptURL, amountCents)
	if err != nil {
		if err == pgx.ErrNoRows {
			s.logger.Error("admin charge db finalize missing row after stripe success",
				"booking_id", id, "payment_intent_id", piID)
		}
		s.writeError(w, r, http.StatusInternalServerError, "failed to record charge", err)
		return
	}

	// Send receipt email
	go func() {
		data := emailsvc.ReceiptData{
			ResourceName:     settings.ResourceName,
			BookerName:       booking.Name,
			StartTime:        booking.StartTime,
			EndTime:          booking.EndTime,
			AmountCents:      amountCents,
			StripeReceiptURL: receiptURL,
			Timezone:         settings.Timezone,
		}
		if err := s.email.SendReceipt(booking.Email, data); err != nil {
			s.logger.Error("admin send receipt failed", "booking_id", id, "email", booking.Email, "error", err)
		}
	}()

	writeJSON(w, http.StatusOK, bookingToAdmin(updated))
}

func (s *Server) handleAdminGetInsights(w http.ResponseWriter, r *http.Request) {
	insights, err := s.queries.GetBookingInsights(r.Context())
	if err != nil {
		s.writeError(w, r, http.StatusInternalServerError, "failed to load insights", err)
		return
	}
	writeJSON(w, http.StatusOK, insights)
}

func (s *Server) handleAdminGetSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := s.queries.GetSettings(r.Context())
	if err != nil {
		s.writeError(w, r, http.StatusInternalServerError, "failed to load settings", err)
		return
	}
	writeJSON(w, http.StatusOK, settingsToMap(settings, s.cfg.AppURL))
}

func (s *Server) handleAdminUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ResourceName           *string   `json:"resource_name"`
		HourlyRateCents        *int32    `json:"hourly_rate_cents"`
		Currency               *string   `json:"currency"`
		Timezone               *string   `json:"timezone"`
		BookableStart          *string   `json:"bookable_start"`
		BookableEnd            *string   `json:"bookable_end"`
		MinHours               *int32    `json:"min_hours"`
		MaxHours               *int32    `json:"max_hours"`
		ReminderHoursBefore    *int32    `json:"reminder_hours_before"`
		MinLeadHours           *int32    `json:"min_lead_hours"`
		DisplayRefreshMinutes  *int32    `json:"display_refresh_minutes"`
		DisplayFreeHeadline    *string   `json:"display_free_headline"`
		DisplayFreePreopen     *string   `json:"display_free_preopen_headline"`
		DisplayFreeNote        *string   `json:"display_free_note"`
		DisplayFreeMessages    *[]string `json:"display_free_messages"`
		NotificationEmails     *string   `json:"notification_emails"`
		AutoChargeDelayMinutes *int32    `json:"auto_charge_delay_minutes"`
		ReferralSources        *[]string `json:"referral_sources"`
		TermsContent           *string   `json:"terms_content"`
		PrivacyContent         *string   `json:"privacy_content"`
		// Raw so an absent field (leave unchanged) can be told apart from null (clear the window).
		NewCustomerRestriction json.RawMessage   `json:"new_customer_restriction"`
		NewUserGate            *adminNewUserGate `json:"new_user_gate"`
		SecretLink             *adminSecretLink  `json:"secret_link"`
	}
	if !s.readJSONRequest(w, r, &req) {
		return
	}

	params := db.UpdateSettingsParams{
		ResourceName:           req.ResourceName,
		HourlyRateCents:        req.HourlyRateCents,
		Currency:               req.Currency,
		Timezone:               req.Timezone,
		MinHours:               req.MinHours,
		MaxHours:               req.MaxHours,
		ReminderHoursBefore:    req.ReminderHoursBefore,
		MinLeadHours:           req.MinLeadHours,
		DisplayRefreshMinutes:  req.DisplayRefreshMinutes,
		NotificationEmails:     req.NotificationEmails,
		AutoChargeDelayMinutes: req.AutoChargeDelayMinutes,
		ReferralSources:        req.ReferralSources,
		TermsContent:           req.TermsContent,
		PrivacyContent:         req.PrivacyContent,
	}

	if req.DisplayRefreshMinutes != nil && (*req.DisplayRefreshMinutes < 1 || *req.DisplayRefreshMinutes > 60) {
		s.writeError(w, r, http.StatusBadRequest, "display_refresh_minutes must be between 1 and 60", nil)
		return
	}
	if badReq := applyFreeDaySignText(&params, req.DisplayFreeHeadline, req.DisplayFreePreopen, req.DisplayFreeNote, req.DisplayFreeMessages); badReq != "" {
		s.writeError(w, r, http.StatusBadRequest, badReq, nil)
		return
	}
	if req.MinLeadHours != nil && *req.MinLeadHours < 0 {
		s.writeError(w, r, http.StatusBadRequest, "min_lead_hours cannot be negative", nil)
		return
	}
	if req.BookableStart != nil {
		t, err := time.Parse("15:04", *req.BookableStart)
		if err != nil {
			s.writeError(w, r, http.StatusBadRequest, "invalid bookable_start format (HH:MM)", err)
			return
		}
		params.BookableStart = &t
	}
	if req.BookableEnd != nil {
		t, err := time.Parse("15:04", *req.BookableEnd)
		if err != nil {
			s.writeError(w, r, http.StatusBadRequest, "invalid bookable_end format (HH:MM)", err)
			return
		}
		params.BookableEnd = &t
	}
	if len(req.NewCustomerRestriction) > 0 {
		start, end, message, badReq, err := parseNewCustomerRestriction(req.NewCustomerRestriction)
		if badReq != "" {
			s.writeError(w, r, http.StatusBadRequest, badReq, err)
			return
		}
		params.NewCustomerBlockSet = true
		params.NewCustomerBlockStart = start
		params.NewCustomerBlockEnd = end
		params.NewCustomerBlockMessage = &message
	}
	if req.NewUserGate != nil {
		schedule, badReq := parseNewUserGateSchedule(req.NewUserGate.Schedule)
		if badReq != "" {
			s.writeError(w, r, http.StatusBadRequest, badReq, nil)
			return
		}
		question := strings.TrimSpace(req.NewUserGate.Question)
		if question == "" {
			question = defaultNewUserGateQuestion
		}
		params.NewUserGateEnabled = &req.NewUserGate.Enabled
		params.NewUserGateQuestion = &question
		params.NewUserGateSchedule = &schedule
	}
	if req.SecretLink != nil {
		params.SecretLinkEnabled = &req.SecretLink.Enabled
		params.SecretLinkAnyHours = &req.SecretLink.AllowOutsideHours
	}

	settings, err := s.queries.UpdateSettings(r.Context(), params)
	if err != nil {
		s.writeError(w, r, http.StatusInternalServerError, "failed to update settings", err)
		return
	}

	// Turning the link off revokes it: the token is cleared so re-enabling
	// issues a fresh link instead of reviving one that may have leaked.
	if !settings.SecretLinkEnabled && settings.SecretLinkToken != nil {
		settings, err = s.queries.SetSecretLinkToken(r.Context(), "")
		if err != nil {
			s.writeError(w, r, http.StatusInternalServerError, "failed to revoke token", err)
			return
		}
	}

	// Enabling the link with no token issued yet bootstraps one, so the
	// settings response always carries a working URL once enabled. Rotations
	// stay explicit via /admin/secret-link/rotate.
	if settings.SecretLinkEnabled && (settings.SecretLinkToken == nil || *settings.SecretLinkToken == "") {
		token, err := generateSecretLinkToken()
		if err != nil {
			s.writeError(w, r, http.StatusInternalServerError, "failed to generate token", err)
			return
		}
		settings, err = s.queries.SetSecretLinkToken(r.Context(), token)
		if err != nil {
			s.writeError(w, r, http.StatusInternalServerError, "failed to save token", err)
			return
		}
	}
	writeJSON(w, http.StatusOK, settingsToMap(settings, s.cfg.AppURL))
}

func (s *Server) handleAdminListClosures(w http.ResponseWriter, r *http.Request) {
	closures, err := s.queries.ListClosures(r.Context())
	if err != nil {
		s.writeError(w, r, http.StatusInternalServerError, "failed to list closures", err)
		return
	}
	result := make([]map[string]any, len(closures))
	for i, c := range closures {
		result[i] = closureToMap(c)
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleAdminCreateClosure(w http.ResponseWriter, r *http.Request) {
	var req struct {
		StartDate string  `json:"start_date"`
		EndDate   string  `json:"end_date"`
		AllDay    *bool   `json:"all_day"`
		StartTime *string `json:"start_time"`
		EndTime   *string `json:"end_time"`
		Reason    *string `json:"reason"`
	}
	if !s.readJSONRequest(w, r, &req) {
		return
	}

	start, end, allDay, startTime, endTime, badReq, err := parseClosureUpsert(req.StartDate, req.EndDate, req.AllDay, req.StartTime, req.EndTime)
	if badReq != "" {
		s.writeError(w, r, http.StatusBadRequest, badReq, err)
		return
	}
	if err != nil {
		s.writeError(w, r, http.StatusBadRequest, "invalid closure dates", err)
		return
	}

	closure, err := s.queries.CreateClosure(r.Context(), start, end, allDay, startTime, endTime, req.Reason)
	if err != nil {
		s.writeError(w, r, http.StatusInternalServerError, "failed to create closure", err)
		return
	}
	writeJSON(w, http.StatusCreated, closureToMap(closure))
}

func (s *Server) handleAdminUpdateClosure(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		s.writeError(w, r, http.StatusBadRequest, "invalid closure id", err)
		return
	}

	var req struct {
		StartDate string  `json:"start_date"`
		EndDate   string  `json:"end_date"`
		AllDay    *bool   `json:"all_day"`
		StartTime *string `json:"start_time"`
		EndTime   *string `json:"end_time"`
		Reason    *string `json:"reason"`
	}
	if !s.readJSONRequest(w, r, &req) {
		return
	}

	start, end, allDay, startTime, endTime, badReq, err := parseClosureUpsert(req.StartDate, req.EndDate, req.AllDay, req.StartTime, req.EndTime)
	if badReq != "" {
		s.writeError(w, r, http.StatusBadRequest, badReq, err)
		return
	}
	if err != nil {
		s.writeError(w, r, http.StatusBadRequest, "invalid closure dates", err)
		return
	}

	closure, err := s.queries.UpdateClosure(r.Context(), id, start, end, allDay, startTime, endTime, req.Reason)
	if err != nil {
		if err == pgx.ErrNoRows {
			s.writeError(w, r, http.StatusNotFound, "closure not found", err)
			return
		}
		s.writeError(w, r, http.StatusInternalServerError, "failed to update closure", err)
		return
	}
	writeJSON(w, http.StatusOK, closureToMap(closure))
}

func (s *Server) handleAdminDeleteClosure(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		s.writeError(w, r, http.StatusBadRequest, "invalid closure id", err)
		return
	}
	if err := s.queries.DeleteClosure(r.Context(), id); err != nil {
		s.writeError(w, r, http.StatusInternalServerError, "failed to delete closure", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func parseID(r *http.Request) (int32, error) {
	idStr := chi.URLParam(r, "id")
	id, err := strconv.ParseInt(idStr, 10, 32)
	return int32(id), err
}

func settingsToMap(s *db.Settings, appURL string) map[string]any {
	return map[string]any{
		"resource_name":                 s.ResourceName,
		"hourly_rate_cents":             s.HourlyRateCents,
		"currency":                      s.Currency,
		"timezone":                      s.Timezone,
		"bookable_start":                s.BookableStart.Format("15:04"),
		"bookable_end":                  s.BookableEnd.Format("15:04"),
		"min_hours":                     s.MinHours,
		"max_hours":                     s.MaxHours,
		"reminder_hours_before":         s.ReminderHoursBefore,
		"min_lead_hours":                s.MinLeadHours,
		"notification_emails":           s.NotificationEmails,
		"auto_charge_delay_minutes":     s.AutoChargeDelayMinutes,
		"referral_sources":              s.ReferralSources,
		"terms_content":                 s.TermsContent,
		"privacy_content":               s.PrivacyContent,
		"new_customer_restriction":      newCustomerRestrictionToMap(s),
		"new_user_gate":                 newUserGateToMap(s),
		"secret_link":                   secretLinkToMap(s, appURL),
		"display_refresh_minutes":       s.DisplayRefreshMinutes,
		"display_free_headline":         s.DisplayFreeHeadline,
		"display_free_preopen_headline": s.DisplayFreePreopenHeadline,
		"display_free_note":             s.DisplayFreeNote,
		"display_free_messages":         s.DisplayFreeMessages,
	}
}

// secretLinkToMap returns the admin-only secret-link state. It must never be
// included in the public settings payload — the link's existence is private.
func secretLinkToMap(s *db.Settings, appURL string) map[string]any {
	m := map[string]any{
		"enabled":             s.SecretLinkEnabled,
		"allow_outside_hours": s.SecretLinkAnyHours,
		"token":               nil,
		"url":                 nil,
	}
	if s.SecretLinkToken != nil && *s.SecretLinkToken != "" {
		m["token"] = *s.SecretLinkToken
		m["url"] = appURL + secretLinkURLPath + *s.SecretLinkToken
	}
	return m
}

// Limits for the free-day door-sign text. The panel is 800px wide, so long
// strings would only be shrunk or cut off there anyway.
const (
	maxSignHeadlineLen = 24
	maxSignNoteLen     = 80
	maxSignMessageLen  = 120
	maxSignMessages    = 50
)

// applyFreeDaySignText validates the free-day sign wording and copies it into
// params, trimmed. Headlines are required; the note may be blank (the line is
// then left off). Blank messages are dropped, and an empty list shows none.
// It returns a bad-request message, or "" when everything is valid.
func applyFreeDaySignText(params *db.UpdateSettingsParams, headline, preopen, note *string, messages *[]string) string {
	for _, f := range []struct {
		name string
		val  *string
		dst  **string
	}{
		{"display_free_headline", headline, &params.DisplayFreeHeadline},
		{"display_free_preopen_headline", preopen, &params.DisplayFreePreopenHeadline},
	} {
		if f.val == nil {
			continue
		}
		v := strings.TrimSpace(*f.val)
		if v == "" {
			return f.name + " cannot be blank"
		}
		if utf8.RuneCountInString(v) > maxSignHeadlineLen {
			return fmt.Sprintf("%s must be at most %d characters", f.name, maxSignHeadlineLen)
		}
		*f.dst = &v
	}
	if note != nil {
		v := strings.TrimSpace(*note)
		if utf8.RuneCountInString(v) > maxSignNoteLen {
			return fmt.Sprintf("display_free_note must be at most %d characters", maxSignNoteLen)
		}
		params.DisplayFreeNote = &v
	}
	if messages != nil {
		cleaned := []string{}
		for _, m := range *messages {
			m = strings.TrimSpace(m)
			if m == "" {
				continue
			}
			if utf8.RuneCountInString(m) > maxSignMessageLen {
				return fmt.Sprintf("each display_free_messages entry must be at most %d characters", maxSignMessageLen)
			}
			cleaned = append(cleaned, m)
		}
		if len(cleaned) > maxSignMessages {
			return fmt.Sprintf("display_free_messages can have at most %d entries", maxSignMessages)
		}
		params.DisplayFreeMessages = &cleaned
	}
	return ""
}

// newUserGateToMap returns the gate settings, always including the schedule as
// an array (never null) so admin clients can round-trip it.
func newUserGateToMap(s *db.Settings) map[string]any {
	schedule := s.NewUserGateSchedule
	if schedule == nil {
		schedule = []db.NewUserWindow{}
	}
	return map[string]any{
		"enabled":  s.NewUserGateEnabled,
		"question": s.NewUserGateQuestion,
		"schedule": schedule,
	}
}

// adminNewUserGate is the settings payload for the pre-schedule question gate.
type adminNewUserGate struct {
	Enabled  bool               `json:"enabled"`
	Question string             `json:"question"`
	Schedule []db.NewUserWindow `json:"schedule"`
}

// adminSecretLink is the settings payload for the secret booking link. The
// token itself is never accepted here — it is issued by the rotate endpoint
// (and bootstrapped on first enable) so client input cannot choose it.
type adminSecretLink struct {
	Enabled           bool `json:"enabled"`
	AllowOutsideHours bool `json:"allow_outside_hours"`
}

// parseNewUserGateSchedule validates the weekly trainer schedule: weekdays
// 0-6, parseable HH:MM times with start before end, and no overlapping windows
// on the same weekday. Windows are returned sorted by weekday, then start.
func parseNewUserGateSchedule(in []db.NewUserWindow) ([]db.NewUserWindow, string) {
	type clockRange struct{ start, end time.Time }
	perDay := map[int][]clockRange{}

	out := make([]db.NewUserWindow, 0, len(in))
	for _, w := range in {
		if w.Weekday < 0 || w.Weekday > 6 {
			return nil, "new_user_gate schedule weekday must be 0 (Sunday) through 6 (Saturday)"
		}
		start, okStart := parseClock(w.Start)
		end, okEnd := parseClock(w.End)
		if !okStart || !okEnd {
			return nil, "new_user_gate schedule times must use HH:MM"
		}
		if !end.After(start) {
			return nil, "new_user_gate schedule end time must be after start time"
		}
		perDay[w.Weekday] = append(perDay[w.Weekday], clockRange{start, end})
		out = append(out, db.NewUserWindow{
			Weekday: w.Weekday,
			Start:   start.Format("15:04"),
			End:     end.Format("15:04"),
		})
	}
	for _, ranges := range perDay {
		sort.Slice(ranges, func(i, j int) bool { return ranges[i].start.Before(ranges[j].start) })
		for i := 1; i < len(ranges); i++ {
			if ranges[i].start.Before(ranges[i-1].end) {
				return nil, "new_user_gate schedule windows overlap on the same weekday"
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Weekday != out[j].Weekday {
			return out[i].Weekday < out[j].Weekday
		}
		return out[i].Start < out[j].Start
	})
	return out, ""
}

// newCustomerRestrictionToMap returns the configured window as an object, or nil when unset.
func newCustomerRestrictionToMap(s *db.Settings) map[string]any {
	if s.NewCustomerBlockStart == nil || s.NewCustomerBlockEnd == nil {
		return nil
	}
	return map[string]any{
		"start_date": s.NewCustomerBlockStart.Format("2006-01-02"),
		"end_date":   s.NewCustomerBlockEnd.Format("2006-01-02"),
		"message":    s.NewCustomerBlockMessage,
	}
}

// parseNewCustomerRestriction decodes the admin payload for the new-customer window.
// A JSON null, or an object with both dates blank, clears the window and returns nil
// dates. badRequest is non-empty when the payload is invalid.
func parseNewCustomerRestriction(raw json.RawMessage) (start, end *time.Time, message string, badRequest string, err error) {
	if string(raw) == "null" {
		return nil, nil, "", "", nil
	}
	var in struct {
		StartDate string `json:"start_date"`
		EndDate   string `json:"end_date"`
		Message   string `json:"message"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, nil, "", "invalid new_customer_restriction object", err
	}
	// Both dates left blank in the admin form means "no window", same as null.
	if strings.TrimSpace(in.StartDate) == "" && strings.TrimSpace(in.EndDate) == "" {
		return nil, nil, "", "", nil
	}
	s, err := time.Parse("2006-01-02", in.StartDate)
	if err != nil {
		return nil, nil, "", "invalid new_customer_restriction start_date (YYYY-MM-DD)", err
	}
	e, err := time.Parse("2006-01-02", in.EndDate)
	if err != nil {
		return nil, nil, "", "invalid new_customer_restriction end_date (YYYY-MM-DD)", err
	}
	if e.Before(s) {
		return nil, nil, "", "new_customer_restriction end_date must be on or after start_date", nil
	}
	return &s, &e, in.Message, "", nil
}

func closureToMap(c *db.Closure) map[string]any {
	m := map[string]any{
		"id":         c.ID,
		"start_date": c.StartDate.Format("2006-01-02"),
		"end_date":   c.EndDate.Format("2006-01-02"),
		"all_day":    c.AllDay,
		"reason":     c.Reason,
		"created_at": c.CreatedAt,
	}
	if c.StartTime != nil {
		m["start_time"] = c.StartTime.Format("15:04")
	} else {
		m["start_time"] = nil
	}
	if c.EndTime != nil {
		m["end_time"] = c.EndTime.Format("15:04")
	} else {
		m["end_time"] = nil
	}
	return m
}

func parseClosureUpsert(startDate, endDate string, allDay *bool, startTimeStr, endTimeStr *string) (start, end time.Time, allDayOut bool, startTime, endTime *time.Time, badRequest string, err error) {
	allDayOut = true
	if allDay != nil {
		allDayOut = *allDay
	}

	start, err = time.Parse("2006-01-02", startDate)
	if err != nil {
		return time.Time{}, time.Time{}, false, nil, nil, "invalid start_date (YYYY-MM-DD)", err
	}
	end, err = time.Parse("2006-01-02", endDate)
	if err != nil {
		return time.Time{}, time.Time{}, false, nil, nil, "invalid end_date (YYYY-MM-DD)", err
	}
	if end.Before(start) {
		return time.Time{}, time.Time{}, false, nil, nil, "end_date must be on or after start_date", nil
	}

	if allDayOut {
		return start, end, true, nil, nil, "", nil
	}

	if startTimeStr == nil || *startTimeStr == "" || endTimeStr == nil || *endTimeStr == "" {
		return time.Time{}, time.Time{}, false, nil, nil, "start_time and end_time are required when all_day is false", nil
	}

	st, err := time.Parse("15:04", *startTimeStr)
	if err != nil {
		return time.Time{}, time.Time{}, false, nil, nil, "invalid start_time (HH:MM)", err
	}
	et, err := time.Parse("15:04", *endTimeStr)
	if err != nil {
		return time.Time{}, time.Time{}, false, nil, nil, "invalid end_time (HH:MM)", err
	}
	if !et.After(st) {
		return time.Time{}, time.Time{}, false, nil, nil, "end_time must be after start_time", nil
	}

	return start, end, false, &st, &et, "", nil
}
