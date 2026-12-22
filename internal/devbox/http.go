package devbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// clockSkew is how far the clocks of Cloudflare and the server may differ.
const clockSkew = 30 * time.Second

// AccessVerifier checks the JWT of Cloudflare Access: signature with the
// team's keys, issuer, audience, expiry and the list of people.
type AccessVerifier struct {
	cfg  Auth
	oidc *oidc.IDTokenVerifier
	log  *slog.Logger
}

// errKeysUnavailable is not a bad token: the middleware answers 500 instead of
// 401, so a client does not start signing in again and again.
var errKeysUnavailable = errors.New("the keys of Cloudflare Access are unavailable")

// NewAccessVerifier returns a verifier that fetches the team's keys.
func NewAccessVerifier(ctx context.Context, cfg Auth, client *http.Client, log *slog.Logger) *AccessVerifier {
	keys := oidc.NewRemoteKeySet(oidc.ClientContext(ctx, client), cfg.TeamDomain+"/cdn-cgi/access/certs")
	return newAccessVerifier(cfg, keys, log)
}

func newAccessVerifier(cfg Auth, keys oidc.KeySet, log *slog.Logger) *AccessVerifier {
	return &AccessVerifier{cfg: cfg, log: log, oidc: oidc.NewVerifier(cfg.TeamDomain, keys, &oidc.Config{
		ClientID:             cfg.Audience,
		SupportedSigningAlgs: []string{oidc.RS256},
		Now:                  func() time.Time { return time.Now().Add(-clockSkew) },
	})}
}

// Verify is a sdkauth.TokenVerifier. Reasons go to the log, never the token.
func (v *AccessVerifier) Verify(ctx context.Context, token string, _ *http.Request) (*sdkauth.TokenInfo, error) {
	tok, err := v.oidc.Verify(ctx, token)
	if err != nil {
		if strings.Contains(err.Error(), "fetching keys") { // go-oidc formats that error with %v
			v.log.Error("access keys unavailable", "error", err)
			return nil, errKeysUnavailable
		}
		v.log.Warn("access token refused", "reason", err.Error())
		return nil, fmt.Errorf("%w: invalid or expired", sdkauth.ErrInvalidToken)
	}
	var claims struct {
		Email string `json:"email"`
	}
	if err := tok.Claims(&claims); err != nil {
		return nil, fmt.Errorf("%w: claims", sdkauth.ErrInvalidToken)
	}
	email := strings.TrimSpace(claims.Email)
	// Service tokens carry common_name instead of email; they are not let in.
	if email == "" || !slices.ContainsFunc(v.cfg.AllowedEmails, func(a string) bool {
		return strings.EqualFold(strings.TrimSpace(a), email)
	}) {
		v.log.Warn("access token refused", "reason", "not an allowed person", "email", email)
		return nil, fmt.Errorf("%w: not an allowed person", sdkauth.ErrInvalidToken)
	}
	return &sdkauth.TokenInfo{UserID: email, Expiration: tok.Expiry}, nil
}

// Handler serves /mcp behind the JWT of Access and an open /healthz.
func Handler(cfg *Config, srv *mcp.Server, verify sdkauth.TokenVerifier, log *slog.Logger) http.Handler {
	streamable := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{
		Stateless:                  true,
		JSONResponse:               true,
		DisableLocalhostProtection: true, // allowHosts does it
		MaxRequestBodyBytes:        1 << 20,
	})
	requireToken := sdkauth.RequireBearerToken(verify, &sdkauth.RequireBearerTokenOptions{ClockSkew: clockSkew})
	public, _ := url.Parse(cfg.PublicURL) // checked by LoadConfig

	mux := http.NewServeMux()
	mux.Handle("/mcp", accessLog(log, allowHost(public.Hostname(), assertionAsBearer(requireToken(streamable)))))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	return mux
}

// assertionAsBearer takes the JWT Access puts in its own header. The
// Authorization header a client sends to Access is an opaque token of Access;
// only the signed JWT counts.
func assertionAsBearer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.Clone(r.Context())
		r.Header.Del("Authorization")
		if jwt := r.Header.Get("Cf-Access-Jwt-Assertion"); jwt != "" {
			r.Header.Set("Authorization", "Bearer "+jwt)
		}
		next.ServeHTTP(w, r)
	})
}

// allowHost refuses other Host headers (DNS rebinding).
func allowHost(allowed string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if host != allowed {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(code int) {
	w.code = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// accessLog writes method, status and time; never headers or bodies.
func accessLog(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, code: http.StatusOK}
		next.ServeHTTP(sw, r)
		log.Info("http", "method", r.Method, "path", r.URL.Path, "status", sw.code,
			"durationMs", time.Since(start).Milliseconds())
	})
}
