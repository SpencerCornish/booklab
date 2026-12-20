package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrLastAdminUser is returned when a delete would remove the final admin user.
var ErrLastAdminUser = errors.New("cannot delete the last admin user")

type Queries struct {
	pool *pgxpool.Pool
}

func New(pool *pgxpool.Pool) *Queries {
	return &Queries{pool: pool}
}

// ----- Settings -----

func (q *Queries) GetSettings(ctx context.Context) (*Settings, error) {
	row := q.pool.QueryRow(ctx, `SELECT id, resource_name, hourly_rate_cents, currency, timezone,
		bookable_start, bookable_end, min_hours, max_hours, reminder_hours_before, notification_emails,
		auto_charge_delay_minutes, referral_sources, terms_content, privacy_content,
		new_customer_block_start, new_customer_block_end, new_customer_block_message, min_lead_hours,
		new_user_gate_enabled, new_user_gate_question, new_user_gate_schedule,
		secret_link_enabled, secret_link_token, secret_link_any_hours,
		display_refresh_minutes,
		display_free_headline, display_free_preopen_headline, display_free_note, display_free_messages
		FROM settings WHERE id = 1`)
	return scanSettings(row)
}

type UpdateSettingsParams struct {
	ResourceName           *string
	HourlyRateCents        *int32
	Currency               *string
	Timezone               *string
	BookableStart          *time.Time
	BookableEnd            *time.Time
	MinHours               *int32
	MaxHours               *int32
	ReminderHoursBefore    *int32
	MinLeadHours           *int32
	NotificationEmails     *string
	AutoChargeDelayMinutes *int32
	ReferralSources        *[]string
	TermsContent           *string
	PrivacyContent         *string
	// NewCustomerBlockSet controls whether the window dates are written at all.
	// COALESCE cannot store NULL, so a nil start/end with Set=true clears the window.
	NewCustomerBlockSet        bool
	NewCustomerBlockStart      *time.Time
	NewCustomerBlockEnd        *time.Time
	NewCustomerBlockMessage    *string
	NewUserGateEnabled         *bool
	NewUserGateQuestion        *string
	NewUserGateSchedule        *[]NewUserWindow
	SecretLinkEnabled          *bool
	SecretLinkAnyHours         *bool
	DisplayRefreshMinutes      *int32
	DisplayFreeHeadline        *string
	DisplayFreePreopenHeadline *string
	DisplayFreeNote            *string
	DisplayFreeMessages        *[]string
}

func (q *Queries) UpdateSettings(ctx context.Context, p UpdateSettingsParams) (*Settings, error) {
	scheduleParam, err := newUserGateScheduleParam(p.NewUserGateSchedule)
	if err != nil {
		return nil, err
	}
	row := q.pool.QueryRow(ctx, `
		UPDATE settings SET
			resource_name               = COALESCE($1, resource_name),
			hourly_rate_cents           = COALESCE($2, hourly_rate_cents),
			currency                    = COALESCE($3, currency),
			timezone                    = COALESCE($4, timezone),
			bookable_start              = COALESCE($5, bookable_start),
			bookable_end                = COALESCE($6, bookable_end),
			min_hours                   = COALESCE($7, min_hours),
			max_hours                   = COALESCE($8, max_hours),
			reminder_hours_before       = COALESCE($9, reminder_hours_before),
			notification_emails         = COALESCE($10, notification_emails),
			auto_charge_delay_minutes   = COALESCE($11, auto_charge_delay_minutes),
			referral_sources            = COALESCE($12, referral_sources),
			terms_content               = COALESCE($13, terms_content),
			privacy_content             = COALESCE($14, privacy_content),
			new_customer_block_start    = CASE WHEN $15::bool THEN $16::date ELSE new_customer_block_start END,
			new_customer_block_end      = CASE WHEN $15::bool THEN $17::date ELSE new_customer_block_end END,
			new_customer_block_message  = COALESCE($18, new_customer_block_message),
			min_lead_hours              = COALESCE($19, min_lead_hours),
			new_user_gate_enabled       = COALESCE($20, new_user_gate_enabled),
			new_user_gate_question      = COALESCE($21, new_user_gate_question),
			new_user_gate_schedule      = COALESCE(($22::text)::jsonb, new_user_gate_schedule),
			secret_link_enabled         = COALESCE($23, secret_link_enabled),
			secret_link_any_hours       = COALESCE($24, secret_link_any_hours),
			display_refresh_minutes     = COALESCE($25, display_refresh_minutes),
			display_free_headline       = COALESCE($26, display_free_headline),
			display_free_preopen_headline = COALESCE($27, display_free_preopen_headline),
			display_free_note           = COALESCE($28, display_free_note),
			display_free_messages       = COALESCE($29, display_free_messages)
		WHERE id = 1
		RETURNING id, resource_name, hourly_rate_cents, currency, timezone,
			bookable_start, bookable_end, min_hours, max_hours, reminder_hours_before,
			notification_emails, auto_charge_delay_minutes, referral_sources,
			terms_content, privacy_content,
			new_customer_block_start, new_customer_block_end, new_customer_block_message, min_lead_hours,
			new_user_gate_enabled, new_user_gate_question, new_user_gate_schedule,
			secret_link_enabled, secret_link_token, secret_link_any_hours,
			display_refresh_minutes,
			display_free_headline, display_free_preopen_headline, display_free_note, display_free_messages`,
		p.ResourceName, p.HourlyRateCents, p.Currency, p.Timezone,
		p.BookableStart, p.BookableEnd, p.MinHours, p.MaxHours, p.ReminderHoursBefore,
		p.NotificationEmails, p.AutoChargeDelayMinutes, p.ReferralSources,
		p.TermsContent, p.PrivacyContent,
		p.NewCustomerBlockSet, p.NewCustomerBlockStart, p.NewCustomerBlockEnd, p.NewCustomerBlockMessage,
		p.MinLeadHours,
		p.NewUserGateEnabled, p.NewUserGateQuestion, scheduleParam,
		p.SecretLinkEnabled, p.SecretLinkAnyHours, p.DisplayRefreshMinutes,
		p.DisplayFreeHeadline, p.DisplayFreePreopenHeadline, p.DisplayFreeNote, p.DisplayFreeMessages,
	)
	return scanSettings(row)
}

// SetSecretLinkToken stores a freshly generated (or rotated) link token. It is
// only called by the admin rotate endpoint and the enable-time bootstrap, never
// with arbitrary client input, so the previous token is unconditionally
// replaced: rotation revokes the old link immediately. An empty argument
// clears the token (NULL), which invalidates the link on its own.
func (q *Queries) SetSecretLinkToken(ctx context.Context, token string) (*Settings, error) {
	row := q.pool.QueryRow(ctx, `
		UPDATE settings SET secret_link_token = NULLIF($1, '') WHERE id = 1
		RETURNING id, resource_name, hourly_rate_cents, currency, timezone,
			bookable_start, bookable_end, min_hours, max_hours, reminder_hours_before,
			notification_emails, auto_charge_delay_minutes, referral_sources,
			terms_content, privacy_content,
			new_customer_block_start, new_customer_block_end, new_customer_block_message, min_lead_hours,
			new_user_gate_enabled, new_user_gate_question, new_user_gate_schedule,
			secret_link_enabled, secret_link_token, secret_link_any_hours,
			display_refresh_minutes,
			display_free_headline, display_free_preopen_headline, display_free_note, display_free_messages`, token)
	return scanSettings(row)
}

// newUserGateScheduleParam serialises the schedule for the jsonb column. A nil
// pointer means "leave unchanged"; a nil slice marshals as [] (cleared), since
// json.Marshal would otherwise emit null and violate the array check.
func newUserGateScheduleParam(windows *[]NewUserWindow) (*string, error) {
	if windows == nil {
		return nil, nil
	}
	slice := *windows
	if slice == nil {
		slice = []NewUserWindow{}
	}
	b, err := json.Marshal(slice)
	if err != nil {
		return nil, fmt.Errorf("marshal new user schedule: %w", err)
	}
	s := string(b)
	return &s, nil
}

func scanSettings(row pgx.Row) (*Settings, error) {
	var s Settings
	var scheduleRaw []byte
	err := row.Scan(
		&s.ID, &s.ResourceName, &s.HourlyRateCents, &s.Currency, &s.Timezone,
		&s.BookableStart, &s.BookableEnd, &s.MinHours, &s.MaxHours, &s.ReminderHoursBefore,
		&s.NotificationEmails, &s.AutoChargeDelayMinutes, &s.ReferralSources,
		&s.TermsContent, &s.PrivacyContent,
		&s.NewCustomerBlockStart, &s.NewCustomerBlockEnd, &s.NewCustomerBlockMessage,
		&s.MinLeadHours,
		&s.NewUserGateEnabled, &s.NewUserGateQuestion, &scheduleRaw,
		&s.SecretLinkEnabled, &s.SecretLinkToken, &s.SecretLinkAnyHours,
		&s.DisplayRefreshMinutes,
		&s.DisplayFreeHeadline, &s.DisplayFreePreopenHeadline, &s.DisplayFreeNote, &s.DisplayFreeMessages,
	)
	if err != nil {
		return nil, err
	}
	if s.ReferralSources == nil {
		s.ReferralSources = []string{}
	}
	if s.DisplayFreeMessages == nil {
		s.DisplayFreeMessages = []string{}
	}
	if len(scheduleRaw) > 0 {
		if err := json.Unmarshal(scheduleRaw, &s.NewUserGateSchedule); err != nil {
			return nil, fmt.Errorf("unmarshal new user schedule: %w", err)
		}
	}
	if s.NewUserGateSchedule == nil {
		s.NewUserGateSchedule = []NewUserWindow{}
	}
	return &s, nil
}

// ----- Bookings -----

// CreateBookingParams carries the insert fields for both booking flows: paid
// (Stripe setup intent + payment method) and free secret-link bookings, where
// the Stripe fields stay nil and ViaSecretLink is true. One query serves both
// so the two paths cannot drift.
type CreateBookingParams struct {
	Name            string
	Email           string
	Metadata        map[string]string
	Start           time.Time
	End             time.Time
	SetupIntentID   *string
	PaymentMethodID *string
	IsNewUser       *bool
	ViaSecretLink   bool
}

func (q *Queries) CreateBooking(ctx context.Context, p CreateBookingParams) (*Booking, error) {
	// metadata is NOT NULL; a nil map would otherwise be written as SQL NULL.
	if p.Metadata == nil {
		p.Metadata = map[string]string{}
	}
	row := q.pool.QueryRow(ctx, `
		INSERT INTO bookings (name, email, metadata, start_time, end_time, stripe_setup_intent_id, stripe_payment_method_id, is_new_user, via_secret_link)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		RETURNING `+bookingColumns,
		p.Name, p.Email, p.Metadata, p.Start, p.End, p.SetupIntentID, p.PaymentMethodID, p.IsNewUser, p.ViaSecretLink,
	)
	return scanBooking(row)
}

func (q *Queries) GetBookingBySetupIntentID(ctx context.Context, setupIntentID string) (*Booking, error) {
	row := q.pool.QueryRow(ctx, `SELECT `+bookingColumns+` FROM bookings WHERE stripe_setup_intent_id = $1`, setupIntentID)
	return scanBooking(row)
}

func (q *Queries) GetBookingByID(ctx context.Context, id int32) (*Booking, error) {
	row := q.pool.QueryRow(ctx, `SELECT `+bookingColumns+` FROM bookings WHERE id = $1`, id)
	return scanBooking(row)
}

func (q *Queries) GetBookingByToken(ctx context.Context, token uuid.UUID) (*Booking, error) {
	row := q.pool.QueryRow(ctx, `SELECT `+bookingColumns+` FROM bookings WHERE cancel_token = $1`, token)
	return scanBooking(row)
}

type ListBookingsParams struct {
	Date   *time.Time
	Status *BookingStatus
}

func (q *Queries) ListBookings(ctx context.Context, p ListBookingsParams) ([]*Booking, error) {
	rows, err := q.pool.Query(ctx, `
		SELECT `+bookingColumns+` FROM bookings
		WHERE ($1::date IS NULL OR start_time::date = $1)
		  AND ($2::text IS NULL OR status = $2::booking_status)
		ORDER BY start_time DESC`,
		p.Date, p.Status,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectBookings(rows)
}

func (q *Queries) ListBookingsOverlapping(ctx context.Context, start, end time.Time) ([]*Booking, error) {
	rows, err := q.pool.Query(ctx, `
		SELECT `+bookingColumns+` FROM bookings
		WHERE status != 'cancelled'
		  AND start_time < $2 AND end_time > $1
		ORDER BY start_time`,
		start, end,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectBookings(rows)
}

func (q *Queries) ListBookingsInRange(ctx context.Context, from, to time.Time) ([]*Booking, error) {
	rows, err := q.pool.Query(ctx, `
		SELECT `+bookingColumns+` FROM bookings
		WHERE start_time >= $1 AND start_time < $2 AND status != 'cancelled'
		ORDER BY start_time`,
		from, to,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectBookings(rows)
}

func (q *Queries) ListBookingsDueReminder(ctx context.Context, withinHours int) ([]*Booking, error) {
	rows, err := q.pool.Query(ctx, `
		SELECT `+bookingColumns+` FROM bookings
		WHERE reminder_sent = FALSE AND status = 'confirmed'
		  AND via_secret_link = FALSE -- secret-link bookings never send email
		  AND start_time BETWEEN NOW() AND NOW() + ($1 || ' hours')::interval
		  AND start_time - created_at >= ($1 || ' hours')::interval`,
		fmt.Sprintf("%d", withinHours),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectBookings(rows)
}

func (q *Queries) UpdateBookingStatus(ctx context.Context, id int32, status BookingStatus) (*Booking, error) {
	row := q.pool.QueryRow(ctx,
		`UPDATE bookings SET status = $2,
			completed_at = CASE WHEN $2::booking_status = 'completed' THEN NOW() ELSE completed_at END
		WHERE id = $1 RETURNING `+bookingColumns,
		id, status,
	)
	return scanBooking(row)
}

func (q *Queries) UpdateBookingEndTime(ctx context.Context, id int32, endTime time.Time) (*Booking, error) {
	row := q.pool.QueryRow(ctx,
		`UPDATE bookings SET end_time = $2 WHERE id = $1 RETURNING `+bookingColumns,
		id, endTime,
	)
	return scanBooking(row)
}

func (q *Queries) UpdateBookingPaymentMethod(ctx context.Context, id int32, pmID string) (*Booking, error) {
	row := q.pool.QueryRow(ctx,
		`UPDATE bookings SET stripe_payment_method_id = $2 WHERE id = $1 RETURNING `+bookingColumns,
		id, pmID,
	)
	return scanBooking(row)
}

func (q *Queries) UpdateBookingCharged(ctx context.Context, id int32, paymentIntentID, receiptURL string, amountCents int32) (*Booking, error) {
	var receiptPtr *string
	if receiptURL != "" {
		receiptPtr = &receiptURL
	}
	row := q.pool.QueryRow(ctx, `
		UPDATE bookings SET status = 'charged', stripe_payment_intent_id = $2,
			stripe_receipt_url = COALESCE($3, stripe_receipt_url), amount_cents = $4
		WHERE id = $1 AND status = 'charging' RETURNING `+bookingColumns,
		id, paymentIntentID, receiptPtr, amountCents,
	)
	return scanBooking(row)
}

// CompleteExpiredBookings transitions all confirmed bookings whose end_time has
// passed to completed, returning them so the caller can send staff notification
// emails. Bookings are eligible with either a payment method on file (paid
// flow) or the secret-link marker (free flow); a paid booking that somehow
// lost its payment method is left alone instead of silently completing.
func (q *Queries) CompleteExpiredBookings(ctx context.Context) ([]*Booking, error) {
	rows, err := q.pool.Query(ctx, `
		UPDATE bookings SET status = 'completed', completed_at = NOW()
		WHERE status = 'confirmed'
		  AND end_time < NOW()
		  AND (stripe_payment_method_id IS NOT NULL OR via_secret_link = TRUE)
		RETURNING `+bookingColumns)
	if err != nil {
		return nil, err
	}
	return collectBookings(rows)
}

// ClaimBookingForCharge atomically marks a completed, unpaid booking as charging.
// Returns pgx.ErrNoRows if the booking is missing or not eligible.
func (q *Queries) ClaimBookingForCharge(ctx context.Context, id int32) (*Booking, error) {
	row := q.pool.QueryRow(ctx, `
		UPDATE bookings
		SET status = 'charging',
		    charge_idempotency_key = COALESCE(charge_idempotency_key, 'charge-booking-' || id || '-' || (charge_attempts + 1))
		WHERE id = $1
		  AND status = 'completed'
		  AND stripe_payment_method_id IS NOT NULL
		  AND stripe_payment_intent_id IS NULL
		  AND amount_cents IS NULL
		RETURNING `+bookingColumns,
		id,
	)
	return scanBooking(row)
}

// ClaimBookingForAutoCharge claims the next eligible booking for auto-charge (at most one row).
// Uses FOR UPDATE SKIP LOCKED so concurrent schedulers do not select the same booking.
// delayMinutes is the configurable charge delay (default 1440 = 24 hours).
func (q *Queries) ClaimBookingForAutoCharge(ctx context.Context, delayMinutes int32) (*Booking, error) {
	row := q.pool.QueryRow(ctx, `
		UPDATE bookings
		SET status = 'charging',
		    charge_idempotency_key = COALESCE(charge_idempotency_key, 'charge-booking-' || id || '-' || (charge_attempts + 1))
		WHERE id = (
			SELECT id FROM bookings
			WHERE status = 'completed'
			  AND completed_at IS NOT NULL
			  AND completed_at < NOW() - ($1 * interval '1 minute')
			  AND stripe_payment_method_id IS NOT NULL
			  AND stripe_payment_intent_id IS NULL
			  AND amount_cents IS NULL
			  AND charge_attempts < 2
			ORDER BY completed_at
			FOR UPDATE SKIP LOCKED
			LIMIT 1
		)
		RETURNING `+bookingColumns, delayMinutes)
	return scanBooking(row)
}

// RevertBookingFromChargingToCompleted undoes a charge claim after a failed payment attempt,
// recording the error message and incrementing the attempt counter. Pass clearIdempotencyKey
// only when Stripe definitely took no payment; otherwise the key is kept so the next attempt
// replays the original request instead of charging again.
func (q *Queries) RevertBookingFromChargingToCompleted(ctx context.Context, id int32, chargeErr string, clearIdempotencyKey bool) error {
	_, err := q.pool.Exec(ctx, `
		UPDATE bookings
		SET status = 'completed',
		    charge_attempts   = charge_attempts + 1,
		    last_charge_error = $2,
		    charge_idempotency_key = CASE WHEN $3 THEN NULL ELSE charge_idempotency_key END
		WHERE id = $1 AND status = 'charging'`,
		id, chargeErr, clearIdempotencyKey,
	)
	return err
}

func (q *Queries) ListBookingsDueAutoCharge(ctx context.Context, delayMinutes int32) ([]*Booking, error) {
	rows, err := q.pool.Query(ctx, `
		SELECT `+bookingColumns+` FROM bookings
		WHERE status = 'completed'
		  AND completed_at IS NOT NULL
		  AND completed_at < NOW() - ($1 * interval '1 minute')
		  AND stripe_payment_method_id IS NOT NULL
		  AND stripe_payment_intent_id IS NULL
		  AND amount_cents IS NULL
		ORDER BY completed_at`, delayMinutes,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectBookings(rows)
}

func (q *Queries) CountPriorBookings(ctx context.Context, email string, excludeID int32) (int64, error) {
	var count int64
	err := q.pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM bookings WHERE email = $1 AND id != $2 AND status != 'cancelled'`,
		email, excludeID,
	).Scan(&count)
	return count, err
}

func (q *Queries) HasCompletedBooking(ctx context.Context, email string) (bool, error) {
	var exists bool
	err := q.pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM bookings WHERE lower(trim(email)) = lower(trim($1)) AND status IN ('completed', 'charging', 'charged'))`,
		email,
	).Scan(&exists)
	return exists, err
}

func (q *Queries) MarkReminderSent(ctx context.Context, id int32) error {
	_, err := q.pool.Exec(ctx, `UPDATE bookings SET reminder_sent = TRUE WHERE id = $1`, id)
	return err
}

func (q *Queries) CancelBooking(ctx context.Context, token uuid.UUID) (*Booking, error) {
	row := q.pool.QueryRow(ctx, `
		UPDATE bookings SET status = 'cancelled'
		WHERE cancel_token = $1 AND status = 'confirmed'
		RETURNING `+bookingColumns,
		token,
	)
	return scanBooking(row)
}

const bookingColumns = `id, name, email, metadata, start_time, end_time, status, cancel_token,
	stripe_setup_intent_id, stripe_payment_method_id, stripe_payment_intent_id,
	stripe_receipt_url, amount_cents, reminder_sent, completed_at,
	charge_attempts, last_charge_error, charge_idempotency_key, created_at, updated_at, is_new_user,
	via_secret_link`

func scanBooking(row pgx.Row) (*Booking, error) {
	var b Booking
	err := row.Scan(
		&b.ID, &b.Name, &b.Email, &b.Metadata, &b.StartTime, &b.EndTime, &b.Status, &b.CancelToken,
		&b.StripeSetupIntentID, &b.StripePaymentMethodID, &b.StripePaymentIntentID,
		&b.StripeReceiptURL, &b.AmountCents, &b.ReminderSent, &b.CompletedAt,
		&b.ChargeAttempts, &b.LastChargeError, &b.ChargeIdempotencyKey, &b.CreatedAt, &b.UpdatedAt, &b.IsNewUser,
		&b.ViaSecretLink,
	)
	if err != nil {
		return nil, err
	}
	return &b, nil
}

func collectBookings(rows pgx.Rows) ([]*Booking, error) {
	var bookings []*Booking
	for rows.Next() {
		b, err := scanBooking(rows)
		if err != nil {
			return nil, err
		}
		bookings = append(bookings, b)
	}
	return bookings, rows.Err()
}

// ----- Closures -----

const closureSelectCols = `id, start_date, end_date, all_day, start_time, end_time, reason, created_at`

func (q *Queries) ListClosures(ctx context.Context) ([]*Closure, error) {
	rows, err := q.pool.Query(ctx, `SELECT `+closureSelectCols+` FROM closures ORDER BY start_date`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectClosures(rows)
}

func (q *Queries) ListClosuresInRange(ctx context.Context, from, to time.Time) ([]*Closure, error) {
	rows, err := q.pool.Query(ctx, `
		SELECT `+closureSelectCols+` FROM closures
		WHERE start_date <= $2::date AND end_date >= $1::date
		ORDER BY start_date`,
		from, to,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectClosures(rows)
}

func (q *Queries) GetClosure(ctx context.Context, id int32) (*Closure, error) {
	row := q.pool.QueryRow(ctx, `SELECT `+closureSelectCols+` FROM closures WHERE id = $1`, id)
	return scanClosure(row)
}

func (q *Queries) CreateClosure(ctx context.Context, start, end time.Time, allDay bool, startTime, endTime *time.Time, reason *string) (*Closure, error) {
	row := q.pool.QueryRow(ctx, `
		INSERT INTO closures (start_date, end_date, all_day, start_time, end_time, reason)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING `+closureSelectCols,
		start, end, allDay, startTime, endTime, reason,
	)
	return scanClosure(row)
}

func (q *Queries) UpdateClosure(ctx context.Context, id int32, start, end time.Time, allDay bool, startTime, endTime *time.Time, reason *string) (*Closure, error) {
	row := q.pool.QueryRow(ctx, `
		UPDATE closures SET start_date = $2, end_date = $3, all_day = $4, start_time = $5, end_time = $6, reason = $7
		WHERE id = $1
		RETURNING `+closureSelectCols,
		id, start, end, allDay, startTime, endTime, reason,
	)
	return scanClosure(row)
}

func (q *Queries) DeleteClosure(ctx context.Context, id int32) error {
	_, err := q.pool.Exec(ctx, `DELETE FROM closures WHERE id = $1`, id)
	return err
}

func scanClosure(row pgx.Row) (*Closure, error) {
	var c Closure
	var startTime, endTime pgtype.Time
	err := row.Scan(&c.ID, &c.StartDate, &c.EndDate, &c.AllDay, &startTime, &endTime, &c.Reason, &c.CreatedAt)
	if err != nil {
		return nil, err
	}
	c.StartTime = pgtypeTimeToPtr(startTime)
	c.EndTime = pgtypeTimeToPtr(endTime)
	return &c, nil
}

func pgtypeTimeToPtr(t pgtype.Time) *time.Time {
	if !t.Valid {
		return nil
	}
	us := t.Microseconds
	h := us / 3600000000
	us %= 3600000000
	m := us / 60000000
	us %= 60000000
	s := us / 1000000
	result := time.Date(0, 1, 1, int(h), int(m), int(s), 0, time.UTC)
	return &result
}

func collectClosures(rows pgx.Rows) ([]*Closure, error) {
	var closures []*Closure
	for rows.Next() {
		c, err := scanClosure(rows)
		if err != nil {
			return nil, err
		}
		closures = append(closures, c)
	}
	return closures, rows.Err()
}

// ----- Admin Users -----

func (q *Queries) GetAdminByUsername(ctx context.Context, username string) (*AdminUser, error) {
	row := q.pool.QueryRow(ctx, `SELECT id, username, password_hash, created_at FROM admin_users WHERE username = $1`, username)
	var u AdminUser
	err := row.Scan(&u.ID, &u.Username, &u.PasswordHash, &u.CreatedAt)
	if err != nil {
		return nil, err
	}
	return &u, nil
}

func (q *Queries) CreateAdminUser(ctx context.Context, username, passwordHash string) (*AdminUser, error) {
	row := q.pool.QueryRow(ctx, `
		INSERT INTO admin_users (username, password_hash) VALUES ($1, $2)
		RETURNING id, username, password_hash, created_at`,
		username, passwordHash,
	)
	var u AdminUser
	err := row.Scan(&u.ID, &u.Username, &u.PasswordHash, &u.CreatedAt)
	if err != nil {
		return nil, err
	}
	return &u, nil
}

func (q *Queries) ListAdminUsers(ctx context.Context) ([]*AdminUserPublic, error) {
	rows, err := q.pool.Query(ctx, `
		SELECT id, username, created_at
		FROM admin_users
		ORDER BY created_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var users []*AdminUserPublic
	for rows.Next() {
		var u AdminUserPublic
		if err := rows.Scan(&u.ID, &u.Username, &u.CreatedAt); err != nil {
			return nil, err
		}
		users = append(users, &u)
	}
	return users, rows.Err()
}

// DeleteAdminUser removes an admin user, but never the final one. It locks the
// admin_users rows for the duration of the transaction so concurrent deletes
// serialize and cannot race past the "last admin" guard. Returns
// ErrLastAdminUser when only one admin remains, or pgx.ErrNoRows when the
// target username does not exist.
func (q *Queries) DeleteAdminUser(ctx context.Context, username string) error {
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	// Lock every admin_users row; a concurrent delete blocks here until we
	// commit, then re-reads the post-delete count.
	if _, err := tx.Exec(ctx, `SELECT 1 FROM admin_users FOR UPDATE`); err != nil {
		return err
	}

	var count int64
	if err := tx.QueryRow(ctx, `SELECT COUNT(*)::bigint FROM admin_users`).Scan(&count); err != nil {
		return err
	}
	if count <= 1 {
		return ErrLastAdminUser
	}

	tag, err := tx.Exec(ctx, `DELETE FROM admin_users WHERE username = $1`, username)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}

	return tx.Commit(ctx)
}

func (q *Queries) UpdateAdminUserPassword(ctx context.Context, username, passwordHash string) error {
	tag, err := q.pool.Exec(ctx, `
		UPDATE admin_users SET password_hash = $2 WHERE username = $1`,
		username, passwordHash,
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return nil
}

// ----- Admin sessions -----

func (q *Queries) CreateAdminSession(ctx context.Context, id, username string, expiresAt time.Time) error {
	_, err := q.pool.Exec(ctx, `
		INSERT INTO admin_sessions (id, username, expires_at) VALUES ($1, $2, $3)`,
		id, username, expiresAt,
	)
	return err
}

func (q *Queries) GetAdminSession(ctx context.Context, id string) (*AdminSession, error) {
	row := q.pool.QueryRow(ctx, `
		SELECT id, username, expires_at, created_at
		FROM admin_sessions
		WHERE id = $1 AND expires_at > NOW()`,
		id,
	)
	var s AdminSession
	err := row.Scan(&s.ID, &s.Username, &s.ExpiresAt, &s.CreatedAt)
	if err != nil {
		return nil, err
	}
	return &s, nil
}

func (q *Queries) DeleteAdminSession(ctx context.Context, id string) error {
	_, err := q.pool.Exec(ctx, `DELETE FROM admin_sessions WHERE id = $1`, id)
	return err
}

func (q *Queries) DeleteAdminSessionsByUsername(ctx context.Context, username string) error {
	_, err := q.pool.Exec(ctx, `DELETE FROM admin_sessions WHERE username = $1`, username)
	return err
}

// ----- Login rate limiting -----

// RecordLoginAttempt inserts an attempt and returns its id. The login handler records the
// attempt as failed before counting and checking the password, so concurrent attempts
// count against each other; MarkLoginAttemptSucceeded flips it once the password matches.
func (q *Queries) RecordLoginAttempt(ctx context.Context, username, ipAddress string, success bool) (int32, error) {
	var id int32
	err := q.pool.QueryRow(ctx, `
		INSERT INTO login_attempts (username, ip_address, success) VALUES ($1, $2, $3)
		RETURNING id`,
		username, ipAddress, success,
	).Scan(&id)
	return id, err
}

func (q *Queries) MarkLoginAttemptSucceeded(ctx context.Context, id int32) error {
	_, err := q.pool.Exec(ctx, `UPDATE login_attempts SET success = true WHERE id = $1`, id)
	return err
}

// DeleteLoginAttempt removes an attempt that was rejected by the rate limit, so only
// attempts that reached the password check count towards the limit.
func (q *Queries) DeleteLoginAttempt(ctx context.Context, id int32) error {
	_, err := q.pool.Exec(ctx, `DELETE FROM login_attempts WHERE id = $1`, id)
	return err
}

func (q *Queries) CountRecentFailedLoginAttemptsByIP(ctx context.Context, ipAddress string, since time.Time) (int64, error) {
	row := q.pool.QueryRow(ctx, `
		SELECT COUNT(*)::bigint FROM login_attempts
		WHERE ip_address = $1 AND success = false AND created_at >= $2`,
		ipAddress, since,
	)
	var n int64
	if err := row.Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

func (q *Queries) CountRecentFailedLoginAttemptsByUsername(ctx context.Context, username string, since time.Time) (int64, error) {
	row := q.pool.QueryRow(ctx, `
		SELECT COUNT(*)::bigint FROM login_attempts
		WHERE username = $1 AND success = false AND created_at >= $2`,
		username, since,
	)
	var n int64
	if err := row.Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

// ----- Booking prepare rate limiting -----

// RecordBookingPrepareAttempt inserts an attempt to create a Stripe SetupIntent and returns its id.
func (q *Queries) RecordBookingPrepareAttempt(ctx context.Context, ipAddress string) (int32, error) {
	var id int32
	err := q.pool.QueryRow(ctx, `
		INSERT INTO booking_prepare_attempts (ip_address) VALUES ($1) RETURNING id`,
		ipAddress,
	).Scan(&id)
	return id, err
}

func (q *Queries) CountRecentBookingPrepareAttempts(ctx context.Context, ipAddress string, since time.Time) (int64, error) {
	var n int64
	err := q.pool.QueryRow(ctx, `
		SELECT COUNT(*)::bigint FROM booking_prepare_attempts
		WHERE ip_address = $1 AND created_at >= $2`,
		ipAddress, since,
	).Scan(&n)
	return n, err
}

func (q *Queries) DeleteBookingPrepareAttempt(ctx context.Context, id int32) error {
	_, err := q.pool.Exec(ctx, `DELETE FROM booking_prepare_attempts WHERE id = $1`, id)
	return err
}

// ----- Booking create rate limiting -----

// RecordBookingCreateAttempt inserts a booking-create attempt and returns its id.
func (q *Queries) RecordBookingCreateAttempt(ctx context.Context, ipAddress string) (int32, error) {
	var id int32
	err := q.pool.QueryRow(ctx, `
		INSERT INTO booking_create_attempts (ip_address) VALUES ($1) RETURNING id`,
		ipAddress,
	).Scan(&id)
	return id, err
}

func (q *Queries) CountRecentBookingCreateAttempts(ctx context.Context, ipAddress string, since time.Time) (int64, error) {
	var n int64
	err := q.pool.QueryRow(ctx, `
		SELECT COUNT(*)::bigint FROM booking_create_attempts
		WHERE ip_address = $1 AND created_at >= $2`,
		ipAddress, since,
	).Scan(&n)
	return n, err
}

func (q *Queries) DeleteBookingCreateAttempt(ctx context.Context, id int32) error {
	_, err := q.pool.Exec(ctx, `DELETE FROM booking_create_attempts WHERE id = $1`, id)
	return err
}

// DeleteRateLimitRecordsBefore prunes login and booking rate-limit attempts older than before.
func (q *Queries) DeleteRateLimitRecordsBefore(ctx context.Context, before time.Time) error {
	if _, err := q.pool.Exec(ctx, `DELETE FROM login_attempts WHERE created_at < $1`, before); err != nil {
		return err
	}
	if _, err := q.pool.Exec(ctx, `DELETE FROM booking_prepare_attempts WHERE created_at < $1`, before); err != nil {
		return err
	}
	_, err := q.pool.Exec(ctx, `DELETE FROM booking_create_attempts WHERE created_at < $1`, before)
	return err
}

// ----- Insights -----

type ReferralSourceCount struct {
	Source string `json:"source"`
	Count  int64  `json:"count"`
}

type CustomerInsight struct {
	Email          string     `json:"email"`
	Name           string     `json:"name"`
	BookingCount   int64      `json:"booking_count"`
	CancelledCount int64      `json:"cancelled_count"`
	RevenueCents   int64      `json:"revenue_cents"`
	LastBookingAt  *time.Time `json:"last_booking_at"`
}

type BookingInsights struct {
	TotalBookings     int64                 `json:"total_bookings"`
	TotalRevenueCents int64                 `json:"total_revenue_cents"`
	UniqueCustomers   int64                 `json:"unique_customers"`
	RecentBookings    int64                 `json:"recent_bookings"`
	BookingsByStatus  map[string]int64      `json:"bookings_by_status"`
	ReferralSources   []ReferralSourceCount `json:"referral_sources"`
	Customers         []CustomerInsight     `json:"customers"`
}

func (q *Queries) GetBookingInsights(ctx context.Context) (*BookingInsights, error) {
	insights := &BookingInsights{
		BookingsByStatus: make(map[string]int64),
		ReferralSources:  []ReferralSourceCount{},
		Customers:        []CustomerInsight{},
	}

	if err := q.pool.QueryRow(ctx, `SELECT COUNT(*) FROM bookings`).Scan(&insights.TotalBookings); err != nil {
		return nil, err
	}

	if err := q.pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(amount_cents), 0)::bigint FROM bookings
		WHERE status = 'charged' AND amount_cents IS NOT NULL`,
	).Scan(&insights.TotalRevenueCents); err != nil {
		return nil, err
	}

	if err := q.pool.QueryRow(ctx, `
		SELECT COUNT(DISTINCT email) FROM bookings WHERE status != 'cancelled'`,
	).Scan(&insights.UniqueCustomers); err != nil {
		return nil, err
	}

	if err := q.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM bookings WHERE created_at >= NOW() - INTERVAL '30 days'`,
	).Scan(&insights.RecentBookings); err != nil {
		return nil, err
	}

	rows, err := q.pool.Query(ctx, `SELECT status::text, COUNT(*)::bigint FROM bookings GROUP BY status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var status string
		var count int64
		if err := rows.Scan(&status, &count); err != nil {
			return nil, err
		}
		insights.BookingsByStatus[status] = count
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	refRows, err := q.pool.Query(ctx, `
		SELECT metadata->>'ReferralSource' AS source, COUNT(*)::bigint AS count
		FROM bookings
		WHERE metadata->>'ReferralSource' IS NOT NULL AND metadata->>'ReferralSource' != ''
		GROUP BY source
		ORDER BY count DESC`)
	if err != nil {
		return nil, err
	}
	defer refRows.Close()
	for refRows.Next() {
		var rc ReferralSourceCount
		if err := refRows.Scan(&rc.Source, &rc.Count); err != nil {
			return nil, err
		}
		insights.ReferralSources = append(insights.ReferralSources, rc)
	}
	if err := refRows.Err(); err != nil {
		return nil, err
	}

	custRows, err := q.pool.Query(ctx, `
		SELECT
			email,
			(ARRAY_AGG(name ORDER BY created_at DESC))[1] AS name,
			COUNT(*) FILTER (WHERE status != 'cancelled')::bigint AS booking_count,
			COUNT(*) FILTER (WHERE status = 'cancelled')::bigint AS cancelled_count,
			COALESCE(SUM(amount_cents) FILTER (WHERE status = 'charged' AND amount_cents IS NOT NULL), 0)::bigint AS revenue_cents,
			MAX(start_time) FILTER (WHERE status != 'cancelled') AS last_booking_at
		FROM bookings
		GROUP BY email
		HAVING COUNT(*) FILTER (WHERE status != 'cancelled') > 0
		ORDER BY revenue_cents DESC, booking_count DESC, email`)
	if err != nil {
		return nil, err
	}
	defer custRows.Close()
	for custRows.Next() {
		var c CustomerInsight
		if err := custRows.Scan(&c.Email, &c.Name, &c.BookingCount, &c.CancelledCount, &c.RevenueCents, &c.LastBookingAt); err != nil {
			return nil, err
		}
		insights.Customers = append(insights.Customers, c)
	}
	if err := custRows.Err(); err != nil {
		return nil, err
	}

	return insights, nil
}
