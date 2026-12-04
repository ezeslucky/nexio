package server

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/ezeslucky/nexio/packages/backend/go-native/pkg/hashcash"
)

type rateBucket struct {
	count   int
	resetAt time.Time
}

type rateLimiter struct {
	mu      sync.Mutex
	buckets map[string]*rateBucket
}

func newRateLimiter() *rateLimiter {
	return &rateLimiter{
		buckets: make(map[string]*rateBucket),
	}
}

func (rl *rateLimiter) allow(key string, limit int, window time.Duration) (bool, int, time.Duration) {
	now := time.Now()
	rl.mu.Lock()
	defer rl.mu.Unlock()

	if len(rl.buckets) > 10000 {
		for k, b := range rl.buckets {
			if now.After(b.resetAt) {
				delete(rl.buckets, k)
			}
		}
	}

	b, ok := rl.buckets[key]
	if !ok || now.After(b.resetAt) {
		b = &rateBucket{
			count:   0,
			resetAt: now.Add(window),
		}
		rl.buckets[key] = b
	}

	b.count++
	remaining := limit - b.count
	if remaining < 0 {
		remaining = 0
	}
	ttl := time.Until(b.resetAt)
	if ttl < time.Second {
		ttl = time.Second
	}
	return b.count <= limit, remaining, ttl
}

func clientIP(r *http.Request) string {
	if cf := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); cf != "" {
		return cf
	}
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		parts := strings.Split(xff, ",")
		if len(parts) > 0 && strings.TrimSpace(parts[0]) != "" {
			return strings.TrimSpace(parts[0])
		}
	}
	if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
		return xri
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil && host != "" {
		return host
	}
	return r.RemoteAddr
}

func (s *Server) rateLimitMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.cfg.RateLimitEnabled || s.limiter == nil {
			next.ServeHTTP(w, r)
			return
		}

		path := r.URL.Path
		if path == "/health" || path == "/api/v1/health" || strings.HasPrefix(path, "/assets/") {
			next.ServeHTTP(w, r)
			return
		}

		tier := "default"
		limit := 120
		window := time.Minute
		if strings.HasPrefix(path, "/api/auth/") ||
			strings.HasPrefix(path, "/api/v1/auth/") ||
			strings.HasPrefix(path, "/api/oauth/") ||
			strings.HasPrefix(path, "/api/v1/oauth/") ||
			strings.HasPrefix(path, "/oauth/") {
			tier = "strict"
			limit = 20
		}

		key := fmt.Sprintf("%s:%s", tier, clientIP(r))
		allowed, remaining, retryAfter := s.limiter.allow(key, limit, window)
		w.Header().Set("X-RateLimit-Limit", fmt.Sprintf("%d", limit))
		w.Header().Set("X-RateLimit-Remaining", fmt.Sprintf("%d", remaining))
		w.Header().Set("X-RateLimit-Reset", fmt.Sprintf("%d", int(retryAfter.Seconds())))

		if !allowed {
			w.Header().Set("Retry-After", fmt.Sprintf("%d", int(retryAfter.Seconds())))
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":  http.StatusTooManyRequests,
				"type":    "TOO_MANY_REQUEST",
				"name":    "TOO_MANY_REQUEST",
				"message": "Too many requests, please try again later.",
			})
			return
		}

		next.ServeHTTP(w, r)
	})
}

func writeJSONError(w http.ResponseWriter, status int, name, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":  status,
		"type":    name,
		"name":    name,
		"message": message,
	})
}

func (s *Server) isTrustedInternalProxy(r *http.Request) bool {
	if s.cfg.InternalProxySecret == "" {
		return false
	}
	provided := r.Header.Get("X-Nexio-Proxy-Secret")
	if len(provided) == 0 || len(provided) != len(s.cfg.InternalProxySecret) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(s.cfg.InternalProxySecret)) == 1
}

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if u := s.getSessionUser(r); u == nil {
			writeJSONError(w, http.StatusUnauthorized, "AUTHENTICATION_REQUIRED", "Authentication required.")
			return
		}
		next(w, r)
	}
}

func (s *Server) requireWorkspaceAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u := s.getSessionUser(r)
		if u == nil {
			writeJSONError(w, http.StatusUnauthorized, "AUTHENTICATION_REQUIRED", "Authentication required.")
			return
		}
		wsID := r.PathValue("workspace_id")
		if wsID != "" && !s.isTrustedInternalProxy(r) && !s.hasWorkspaceAccess(u, wsID) {
			writeJSONError(w, http.StatusForbidden, "ACTION_FORBIDDEN", "You do not have access to this workspace.")
			return
		}
		next(w, r)
	}
}

func (s *Server) hasWorkspaceAccess(u *UserInfo, wsID string) bool {
	if u == nil || u.ID == "" || wsID == "" {
		return false
	}
	if !s.cfg.RequireAuth && !s.cfg.Production && u.ID == "user-dev" {
		return true
	}

	s.cloudWorkspacesMu.RLock()
	for _, ws := range s.cloudWorkspaces {
		if ws.ID == wsID && ws.OwnerID == u.ID {
			s.cloudWorkspacesMu.RUnlock()
			return true
		}
	}
	s.cloudWorkspacesMu.RUnlock()

	s.workspaceMembersMu.RLock()
	members, ok := s.workspaceMembers[wsID]
	s.workspaceMembersMu.RUnlock()
	if ok {
		for _, m := range members {
			if m.UserID == u.ID && (m.State == "" || strings.EqualFold(m.State, "active") || strings.EqualFold(m.State, "Accepted")) {
				return true
			}
		}
	}
	return false
}

type captchaChallengeRecord struct {
	Resource  string
	ExpiresAt time.Time
}

func (s *Server) issueCaptchaChallenge() (string, string) {
	challenge := "cap_" + randomHex(16)
	resource := "res_" + randomHex(16)

	s.captchaMu.Lock()
	now := time.Now()
	if len(s.captchaChallenges) > 5000 {
		for k, v := range s.captchaChallenges {
			if now.After(v.ExpiresAt) {
				delete(s.captchaChallenges, k)
			}
		}
	}
	s.captchaChallenges[challenge] = captchaChallengeRecord{
		Resource:  resource,
		ExpiresAt: now.Add(5 * time.Minute),
	}
	s.captchaMu.Unlock()
	return challenge, resource
}

func (s *Server) consumeCaptchaChallenge(challenge string) (string, bool) {
	if challenge == "" {
		return "", false
	}
	s.captchaMu.Lock()
	defer s.captchaMu.Unlock()
	rec, ok := s.captchaChallenges[challenge]
	if !ok {
		return "", false
	}
	delete(s.captchaChallenges, challenge)
	if time.Now().After(rec.ExpiresAt) {
		return "", false
	}
	return rec.Resource, true
}

func (s *Server) verifyCaptchaRequest(r *http.Request) bool {
	if !s.cfg.CaptchaEnabled {
		return true
	}

	token := strings.TrimSpace(r.Header.Get("x-captcha-token"))
	provider := strings.TrimSpace(r.Header.Get("x-captcha-provider"))
	challenge := strings.TrimSpace(r.Header.Get("x-captcha-challenge"))
	if token == "" || provider == "" {
		return false
	}

	switch provider {
	case "hashcash":
		resource, ok := s.consumeCaptchaChallenge(challenge)
		if !ok {
			return false
		}
		bits := s.cfg.CaptchaBits
		if bits == 0 {
			bits = hashcash.DefaultBits
		}
		return hashcash.VerifyChallengeResponse(token, bits, resource)
	case "turnstile":
		if s.cfg.TurnstileSecret == "" {
			return false
		}
		form := url.Values{}
		form.Set("secret", s.cfg.TurnstileSecret)
		form.Set("response", token)
		if ip := clientIP(r); ip != "" {
			form.Set("remoteip", ip)
		}
		client := &http.Client{Timeout: 5 * time.Second}
		resp, err := client.PostForm("https://challenges.cloudflare.com/turnstile/v0/siteverify", form)
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		var out struct {
			Success bool `json:"success"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			return false
		}
		return out.Success
	default:
		return false
	}
}

func isSafeRelativeRedirect(raw string) bool {
	if raw == "" {
		return false
	}
	if !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") {
		return false
	}
	return !strings.ContainsAny(raw, "\r\n")
}
