package api

import (
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"

	"github.com/spencercornish/booklab/internal/config"
	"github.com/spencercornish/booklab/internal/db"
	emailsvc "github.com/spencercornish/booklab/internal/email"
	stripesvc "github.com/spencercornish/booklab/internal/stripe"
)

type Server struct {
	cfg     *config.Config
	queries *db.Queries
	stripe  stripesvc.Client
	email   *emailsvc.Service
	webFS   fs.FS
	logger  *slog.Logger

	trustedProxies []netip.Prefix
	displayImages  displayImageCache
}

func New(cfg *config.Config, queries *db.Queries, stripe stripesvc.Client, email *emailsvc.Service, webFS fs.FS, log *slog.Logger) *Server {
	if log == nil {
		log = slog.Default()
	}
	logger := log.With("component", "api")
	// config.Load already rejects a bad TRUSTED_PROXIES; this only fails for hand-built configs.
	trusted, err := cfg.TrustedProxyPrefixes()
	if err != nil {
		logger.Error("invalid trusted proxies, trusting none", "error", err)
		trusted = nil
	}
	return &Server{
		cfg: cfg, queries: queries, stripe: stripe, email: email, webFS: webFS,
		logger: logger, trustedProxies: trusted,
	}
}

func (s *Server) slogRequestLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
		next.ServeHTTP(ww, r)
		status := ww.Status()
		if status == 0 {
			status = 200
		}
		attrs := []any{
			"method", r.Method,
			"path", logPath(r.URL.Path),
			"status", status,
			"duration_ms", time.Since(start).Milliseconds(),
			"remote_addr", r.RemoteAddr,
			"client_ip", s.clientIP(r),
		}
		level := s.httpRequestLogLevel(r.URL.Path, status)
		s.logger.Log(r.Context(), level, "http_request", attrs...)
	})
}

func (s *Server) Handler() http.Handler {
	r := chi.NewRouter()

	r.Use(s.securityHeaders)
	r.Use(middleware.Recoverer)
	r.Use(s.slogRequestLogger)
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins:   s.cfg.AllowedCORSOrigins(),
		AllowedMethods:   []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowedHeaders:   []string{"Accept", "Authorization", "Content-Type", "X-CSRF-Token", "X-Secret-Token"},
		AllowCredentials: true,
	}))

	// API routes
	r.Route("/api", func(r chi.Router) {
		// Public
		r.Get("/health", s.handleHealth)
		r.Get("/settings/public", s.handleGetPublicSettings)
		r.Get("/terms", s.handleGetTerms)
		r.Get("/privacy", s.handleGetPrivacy)
		r.Get("/secret-link/verify", s.handleSecretLinkVerify)
		r.Get("/availability", s.handleGetAvailability)
		r.Get("/availability/days", s.handleGetAvailableDays)
		r.Post("/bookings/prepare", s.handlePrepareBooking)
		r.Post("/bookings", s.handleCreateBooking)
		r.Get("/bookings/{token}", s.handleGetBooking)
		r.Post("/bookings/{token}/cancel", s.handleCancelBooking)

		// E-ink door-sign displays (TRMNL firmware protocol; see docs/eink-display.md).
		// Firmware 1.5.12 and earlier call /api/setup/ with a trailing slash and do
		// not follow redirects, so the slash form must be served directly, not
		// redirected. Display and log get the same treatment for older builds.
		r.Get("/setup", s.handleDisplaySetup)
		r.Get("/setup/", s.handleDisplaySetup)
		r.Get("/display", s.handleDisplayPoll)
		r.Get("/display/", s.handleDisplayPoll)
		r.Get("/display/image/{token}/{file}", s.handleDisplayImage)
		r.Post("/log", s.handleDisplayLog)
		r.Post("/log/", s.handleDisplayLog)

		// Admin
		r.Post("/admin/login", s.handleAdminLogin)
		r.Post("/admin/logout", s.handleAdminLogout)
		r.Group(func(r chi.Router) {
			r.Use(s.requireAdmin)
			r.Use(s.csrfProtect)
			r.Get("/admin/bookings", s.handleAdminListBookings)
			r.Patch("/admin/bookings/{id}", s.handleAdminUpdateBooking)
			r.Post("/admin/bookings/{id}/charge", s.handleAdminChargeBooking)
			r.Get("/admin/settings", s.handleAdminGetSettings)
			r.Put("/admin/settings", s.handleAdminUpdateSettings)
			r.Get("/admin/insights", s.handleAdminGetInsights)
			r.Post("/admin/secret-link/rotate", s.handleAdminRotateSecretLink)
			r.Get("/admin/users", s.handleAdminListUsers)
			r.Post("/admin/users", s.handleAdminCreateUser)
			r.Put("/admin/users/me/password", s.handleAdminChangePassword)
			r.Delete("/admin/users/{username}", s.handleAdminDeleteUser)
			r.Get("/admin/closures", s.handleAdminListClosures)
			r.Post("/admin/closures", s.handleAdminCreateClosure)
			r.Put("/admin/closures/{id}", s.handleAdminUpdateClosure)
			r.Delete("/admin/closures/{id}", s.handleAdminDeleteClosure)
			r.Get("/admin/displays", s.handleAdminListDisplays)
			r.Get("/admin/displays/preview.png", s.handleAdminDisplayPreview)
			r.Patch("/admin/displays/{id}", s.handleAdminUpdateDisplay)
			r.Delete("/admin/displays/{id}", s.handleAdminDeleteDisplay)
		})
	})

	// Serve SPA for all other routes
	r.Get("/*", s.handleSPA)

	return r
}

func (s *Server) handleSPA(w http.ResponseWriter, r *http.Request) {
	if s.webFS == nil {
		s.logger.Warn("spa_not_available", "path", logPath(r.URL.Path))
		http.Error(w, "frontend not built", http.StatusServiceUnavailable)
		return
	}

	urlPath := r.URL.Path
	if isProbePath(urlPath) {
		http.NotFound(w, r)
		return
	}

	if urlPath == "/" {
		http.ServeFileFS(w, r, s.webFS, "index.html")
		return
	}

	rel := strings.TrimPrefix(urlPath, "/")
	if f, err := s.webFS.Open(rel); err == nil {
		f.Close()
		http.FileServer(http.FS(s.webFS)).ServeHTTP(w, r)
		return
	}

	if isSPARoute(urlPath) {
		http.ServeFileFS(w, r, s.webFS, "index.html")
		return
	}

	http.NotFound(w, r)
}

func (s *Server) Addr() string {
	return fmt.Sprintf(":%d", s.cfg.Port)
}
