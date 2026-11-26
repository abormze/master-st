package api

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"strings"
	"time"

	"masterst/internal/config"
)

// Cipher is the stored password hash.
func Cipher(login, pass string) string {
	h := sha256.Sum256([]byte("master-st:" + login + ":" + pass))
	return "s1:" + hex.EncodeToString(h[:])
}

// checkUser validates login:password against users (type 1 = admin, 2 = observer, 3 = user).
func (s *Server) checkUser(login, pass string) (config.M, bool) {
	u, ok := s.Cfg.Users()[login]
	if !ok || !config.Enabled(u) {
		return nil, false
	}
	want := config.Str(u, "cipher")
	if want == "" {
		want = Cipher(login, config.Str(u, "password"))
	}
	if subtle.ConstantTimeCompare([]byte(want), []byte(Cipher(login, pass))) != 1 {
		return nil, false
	}
	if exp := config.Num(u, "expire"); exp > 0 && int64(exp) < time.Now().Unix() {
		return nil, false
	}
	return u, true
}

func parseToken(tok string) (string, string) {
	login, pass, _ := strings.Cut(tok, ":")
	return login, pass
}

func (s *Server) authRequest(r *http.Request) (string, config.M, bool) {
	h := r.Header.Get("Authorization")
	if strings.HasPrefix(h, "Basic ") {
		b, err := base64.StdEncoding.DecodeString(h[6:])
		if err == nil {
			l, p := parseToken(string(b))
			if u, ok := s.checkUser(l, p); ok {
				return l, u, true
			}
		}
	}
	return "", nil, false
}

func userType(u config.M) int {
	t := int(config.Num(u, "type"))
	if t == 0 {
		return 1
	}
	return t
}
