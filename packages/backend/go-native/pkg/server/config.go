package server

import (
	"crypto/rand"
	"encoding/hex"
	"log"
	"os"
	"strconv"
	"strings"
)

type Config struct {
	Host                string
	Port                string
	StoragePath         string
	JWTSecret           string
	Production          bool
	RequireAuth         bool
	RateLimitEnabled    bool
	CaptchaEnabled      bool
	CaptchaBits         uint32
	TurnstileSecret     string
	TurnstileSiteKey    string
	InternalProxySecret string
}

func envBool(key string, fallback bool) bool {
	val := strings.TrimSpace(os.Getenv(key))
	if val == "" {
		return fallback
	}
	return strings.EqualFold(val, "true") || val == "1" || strings.EqualFold(val, "yes")
}

func generateRandomSecretHex(numBytes int) string {
	b := make([]byte, numBytes)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	return hex.EncodeToString(b)
}

func LoadConfig() Config {
	host := os.Getenv("NEXIO_HOST")
	if host == "" {
		host = "0.0.0.0"
	}

	port := os.Getenv("NEXIO_SERVER_PORT")
	if port == "" {
		port = os.Getenv("PORT")
	}
	if port == "" {
		port = "3010"
	}

	storagePath := os.Getenv("NEXIO_STORAGE_PATH")
	if storagePath == "" {
		storagePath = "./data"
	}

	nodeEnv := strings.TrimSpace(os.Getenv("NODE_ENV"))
	nexioEnv := strings.TrimSpace(os.Getenv("NEXIO_ENV"))
	production := strings.EqualFold(nodeEnv, "production") || strings.EqualFold(nexioEnv, "production")

	requireAuth := production || envBool("NEXIO_REQUIRE_AUTH", false)
	rateLimitEnabled := envBool("RATE_LIMIT_ENABLED", true)
	captchaEnabled := envBool("CAPTCHA_ENABLED", production)

	var captchaBits uint32 = 20
	if rawBits := strings.TrimSpace(os.Getenv("CAPTCHA_BITS")); rawBits != "" {
		if parsed, err := strconv.ParseUint(rawBits, 10, 32); err == nil && parsed >= 16 && parsed <= 28 {
			captchaBits = uint32(parsed)
		}
	}

	jwtSecret := os.Getenv("NEXIO_JWT_SECRET")
	if jwtSecret == "" {
		if production {
			log.Printf("[Nexio Go Server] WARNING: NEXIO_JWT_SECRET is unset in production; generating ephemeral 256-bit secret.")
			jwtSecret = generateRandomSecretHex(32)
		} else {
			jwtSecret = "nexio-default-development-jwt-secret-key-32b"
		}
	}

	return Config{
		Host:                host,
		Port:                port,
		StoragePath:         storagePath,
		JWTSecret:           jwtSecret,
		Production:          production,
		RequireAuth:         requireAuth,
		RateLimitEnabled:    rateLimitEnabled,
		CaptchaEnabled:      captchaEnabled,
		CaptchaBits:         captchaBits,
		TurnstileSecret:     strings.TrimSpace(os.Getenv("TURNSTILE_SECRET_KEY")),
		TurnstileSiteKey:    strings.TrimSpace(os.Getenv("TURNSTILE_SITE_KEY")),
		InternalProxySecret: strings.TrimSpace(os.Getenv("NEXIO_INTERNAL_PROXY_SECRET")),
	}
}
