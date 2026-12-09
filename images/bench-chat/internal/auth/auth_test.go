package auth

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"
)

const secret = "test-secret"

var now = time.Unix(1_800_000_000, 0)

func claimsAt(t time.Time) map[string]any {
	return map[string]any{
		"sub": "user-a", "email": "a@example.invalid", "name": "A", "role": "user",
		"iss": "open-webui", "iat": t.Unix(), "exp": t.Unix() + 300,
	}
}

func verifier() *Verifier {
	return NewVerifier([]string{"key-1", " key-2 "}, " "+secret+"\n").WithClock(func() time.Time { return now })
}

func TestClientKey(t *testing.T) {
	v := verifier()
	for h, want := range map[string]bool{
		"Bearer key-1": true, "Bearer key-2": true, "Bearer key-3": false,
		"key-1": false, "": false, "Bearer ": false, "Basic key-1": false,
	} {
		if got := v.ClientKey(h); got != want {
			t.Errorf("ClientKey(%q) = %v, want %v", h, got, want)
		}
	}
	if NewVerifier(nil, secret).ClientKey("Bearer ") {
		t.Error("no configured keys must accept nothing")
	}
}

func TestVerify(t *testing.T) {
	v := verifier()
	good := Sign(secret, claimsAt(now))
	u, err := v.Verify(good)
	if err != nil || u.Sub != "user-a" || u.Role != "user" {
		t.Fatalf("good token: %+v %v", u, err)
	}

	expired := claimsAt(now.Add(-10 * time.Minute))
	future := claimsAt(now)
	future["iat"] = now.Add(time.Hour).Unix()
	noSub := claimsAt(now)
	noSub["sub"] = " "
	badIss := claimsAt(now)
	badIss["iss"] = "someone-else"
	noExp := claimsAt(now)
	delete(noExp, "exp")

	parts := strings.Split(good, ".")
	noneHdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	hs512 := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS512","typ":"JWT"}`))
	tampered := base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"user-b","iss":"open-webui","exp":1900000000}`))

	cases := map[string]struct {
		tok  string
		want error
	}{
		"missing":       {"", ErrMissing},
		"garbage":       {"abc", ErrMalformed},
		"wrong secret":  {Sign("other", claimsAt(now)), ErrSignature},
		"alg none":      {noneHdr + "." + parts[1] + ".", ErrAlg},
		"alg HS512":     {hs512 + "." + parts[1] + "." + parts[2], ErrAlg},
		"tampered body": {parts[0] + "." + tampered + "." + parts[2], ErrSignature},
		"expired":       {Sign(secret, expired), ErrExpired},
		"no exp":        {Sign(secret, noExp), ErrExpired},
		"iat in future": {Sign(secret, future), ErrClaims},
		"empty sub":     {Sign(secret, noSub), ErrClaims},
		"bad issuer":    {Sign(secret, badIss), ErrIssuer},
	}
	for name, c := range cases {
		if _, err := v.Verify(c.tok); !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %v", name, err, c.want)
		}
	}
	if _, err := NewVerifier(nil, "").Verify(good); err == nil {
		t.Error("an empty secret must reject every token")
	}
}
