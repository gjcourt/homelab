// Package auth checks the two credentials every bench-chat request carries:
// the client key Open WebUI sends as a Bearer token, and the HS256 JWT it
// mints per request (X-OpenWebUI-User-Jwt) to say which user is asking.
//
// The JWT shape is Open WebUI v0.11.4's utils/headers.py _mint_forward_user_jwt:
// {sub, email, name, role, iss: "open-webui", iat, exp}, signed with
// FORWARD_USER_INFO_HEADER_JWT_SECRET (stripped of surrounding whitespace).
package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Issuer is the iss claim Open WebUI puts in every forwarded-user JWT.
const Issuer = "open-webui"

// Errors returned by Verify. Each maps to a metrics label; none is shown to
// the caller beyond "unauthorized".
var (
	ErrMissing   = errors.New("missing")
	ErrMalformed = errors.New("malformed")
	ErrAlg       = errors.New("bad alg")
	ErrSignature = errors.New("bad signature")
	ErrIssuer    = errors.New("bad issuer")
	ErrExpired   = errors.New("expired")
	ErrClaims    = errors.New("bad claims")
)

// User is the verified identity. Only Sub is used to key sessions; the rest
// is never logged.
type User struct {
	Sub  string
	Role string
}

// Verifier checks client keys and user JWTs.
type Verifier struct {
	keys   [][32]byte // SHA-256 of each key
	secret []byte
	leeway time.Duration
	now    func() time.Time
}

// NewVerifier builds a Verifier. keys are the accepted client keys (more than
// one allows a rotation); secret is the shared JWT secret.
func NewVerifier(keys []string, secret string) *Verifier {
	v := &Verifier{secret: []byte(strings.TrimSpace(secret)), leeway: 10 * time.Second, now: time.Now}
	for _, k := range keys {
		if k = strings.TrimSpace(k); k != "" {
			v.keys = append(v.keys, sha256.Sum256([]byte(k)))
		}
	}
	return v
}

// WithClock replaces the clock, for tests.
func (v *Verifier) WithClock(now func() time.Time) *Verifier {
	v.now = now
	return v
}

// ClientKey reports whether the Authorization header carries an accepted key.
// Digests are compared, every one in constant time, so timing reveals neither
// which key matched nor any key's length.
func (v *Verifier) ClientKey(authorization string) bool {
	tok, ok := strings.CutPrefix(authorization, "Bearer ")
	if !ok || len(v.keys) == 0 {
		return false
	}
	got := sha256.Sum256([]byte(strings.TrimSpace(tok)))
	match := 0
	for _, k := range v.keys {
		match |= subtle.ConstantTimeCompare(got[:], k[:])
	}
	return match == 1
}

type header struct {
	Alg string `json:"alg"`
}

type claims struct {
	Sub  string   `json:"sub"`
	Role string   `json:"role"`
	Iss  string   `json:"iss"`
	Exp  *float64 `json:"exp"`
	Iat  *float64 `json:"iat"`
}

// Verify checks an Open WebUI forwarded-user JWT: HS256 only, a valid
// signature, iss=open-webui, an exp in the future and a non-empty sub.
func (v *Verifier) Verify(token string) (User, error) {
	if token == "" {
		return User{}, ErrMissing
	}
	if len(v.secret) == 0 {
		return User{}, ErrSignature
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return User{}, ErrMalformed
	}
	hb, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return User{}, ErrMalformed
	}
	var h header
	if err := json.Unmarshal(hb, &h); err != nil {
		return User{}, ErrMalformed
	}
	// Pinned: never trust the token to choose its own algorithm.
	if h.Alg != "HS256" {
		return User{}, ErrAlg
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return User{}, ErrMalformed
	}
	mac := hmac.New(sha256.New, v.secret)
	mac.Write([]byte(parts[0] + "." + parts[1]))
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return User{}, ErrSignature
	}
	pb, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return User{}, ErrMalformed
	}
	var c claims
	if err := json.Unmarshal(pb, &c); err != nil {
		return User{}, ErrMalformed
	}
	if c.Iss != Issuer {
		return User{}, ErrIssuer
	}
	now := v.now()
	if c.Exp == nil || now.After(time.Unix(int64(*c.Exp), 0).Add(v.leeway)) {
		return User{}, ErrExpired
	}
	if c.Iat != nil && time.Unix(int64(*c.Iat), 0).After(now.Add(v.leeway)) {
		return User{}, ErrClaims
	}
	if strings.TrimSpace(c.Sub) == "" {
		return User{}, ErrClaims
	}
	return User{Sub: c.Sub, Role: c.Role}, nil
}

// Sign mints a token the way Open WebUI does. It exists for tests and for the
// staging smoke script; the bridge itself never signs.
func Sign(secret string, payload map[string]any) string {
	hb, _ := json.Marshal(map[string]string{"alg": "HS256", "typ": "JWT"})
	pb, _ := json.Marshal(payload)
	in := base64.RawURLEncoding.EncodeToString(hb) + "." + base64.RawURLEncoding.EncodeToString(pb)
	mac := hmac.New(sha256.New, []byte(strings.TrimSpace(secret)))
	mac.Write([]byte(in))
	return in + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
