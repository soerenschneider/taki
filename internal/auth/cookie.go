package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// signer signs cookie values with HMAC-SHA256, so the browser can keep
// them but not change them.
type signer struct {
	key []byte
}

type envelope struct {
	Exp  int64           `json:"exp"`
	Data json.RawMessage `json:"data"`
}

var errInvalid = errors.New("invalid or expired cookie")

// encode returns v signed for purpose, valid for ttl. The purpose keeps one
// kind of cookie from being passed off as another.
func (s signer) encode(purpose string, v any, ttl time.Duration) string {
	data, _ := json.Marshal(v)
	payload, _ := json.Marshal(envelope{Exp: time.Now().Add(ttl).Unix(), Data: data})
	p := base64.RawURLEncoding.EncodeToString(payload)
	return p + "." + base64.RawURLEncoding.EncodeToString(s.mac(purpose, p))
}

// decode checks the signature and expiry of value and unmarshals it into v.
func (s signer) decode(purpose, value string, v any) error {
	p, sig, ok := strings.Cut(value, ".")
	if !ok {
		return errInvalid
	}
	got, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil || !hmac.Equal(got, s.mac(purpose, p)) {
		return errInvalid
	}
	payload, err := base64.RawURLEncoding.DecodeString(p)
	if err != nil {
		return errInvalid
	}
	var env envelope
	if json.Unmarshal(payload, &env) != nil || time.Now().Unix() >= env.Exp {
		return errInvalid
	}
	if json.Unmarshal(env.Data, v) != nil {
		return errInvalid
	}
	return nil
}

func (s signer) mac(purpose, payload string) []byte {
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte(purpose + "\x00" + payload))
	return m.Sum(nil)
}

// LoadKey reads the cookie signing key from path, creating a random one
// there first if there is none. Keeping it in a file keeps sessions valid
// across restarts; deleting it logs everyone out.
func LoadKey(path string) ([]byte, error) {
	key, err := os.ReadFile(path)
	if err == nil {
		if len(key) < 32 {
			return nil, fmt.Errorf("session key %s: too short; delete it to have a new one made", path)
		}
		return key, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("session key: %w", err)
	}
	key = make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("session key: %w", err)
	}
	if err := os.WriteFile(path, key, 0o600); err != nil {
		return nil, fmt.Errorf("session key: %w", err)
	}
	return key, nil
}
