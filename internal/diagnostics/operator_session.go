package diagnostics

import (
	"database/sql"
	"errors"
	"net"
	"net/http"
	"time"
)

const (
	operatorCookie          = "logcenter_operator_session"
	operatorSessionLifetime = 365 * 24 * time.Hour
)

var operatorOrigin = http.NewCrossOriginProtection()

func operatorSessionCookie(r *http.Request, value string, maxAge int) *http.Cookie {
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = r.Host
	}
	ip := net.ParseIP(host)
	loopback := host == "localhost" || (ip != nil && ip.IsLoopback())
	return &http.Cookie{
		Name: operatorCookie, Value: value, Path: "/v1/admin", MaxAge: maxAge,
		HttpOnly: true, Secure: r.TLS != nil || !loopback, SameSite: http.SameSiteStrictMode,
	}
}

func (s *Server) startOperatorSession(w http.ResponseWriter, r *http.Request, p principal) error {
	if err := operatorOrigin.Check(r); err != nil {
		return fail(http.StatusForbidden, "cross_origin", "operator requests must originate from the console")
	}
	token := id() + id()
	now := s.now()
	err := s.store.write(r.Context(), "", func(q querySet) error {
		if _, err := q.exec(r.Context(), "DELETE FROM operator_sessions WHERE expires_at <= ?", now.Unix()); err != nil {
			return err
		}
		if cookie, err := r.Cookie(operatorCookie); err == nil {
			if _, err := q.exec(r.Context(), "DELETE FROM operator_sessions WHERE token_hash = ?", fingerprint([]byte(cookie.Value))); err != nil {
				return err
			}
		}
		_, err := q.exec(r.Context(), `INSERT INTO operator_sessions (token_hash, operator_name, operator_key_hash, expires_at)
			VALUES (?, ?, ?, ?)`, fingerprint([]byte(token)), p.Subject, fingerprint([]byte(s.config.OperatorKeys[p.Subject])),
			now.Add(operatorSessionLifetime).Unix())
		return err
	})
	if err != nil {
		return err
	}
	http.SetCookie(w, operatorSessionCookie(r, token, int(operatorSessionLifetime/time.Second)))
	return writeJSON(w, http.StatusOK, map[string]string{"operator": p.Subject})
}

func (s *Server) authenticateOperatorSession(w http.ResponseWriter, r *http.Request) (principal, error) {
	unauthorized := fail(http.StatusUnauthorized, "unauthorized", "an operator session is required")
	cookie, err := r.Cookie(operatorCookie)
	if err != nil || len(cookie.Value) != 64 {
		return principal{}, unauthorized
	}
	if err := operatorOrigin.Check(r); err != nil {
		return principal{}, fail(http.StatusForbidden, "cross_origin", "operator requests must originate from the console")
	}
	var name, keyHash string
	var expires int64
	now := s.now()
	tokenHash := fingerprint([]byte(cookie.Value))
	q := s.store.read()
	err = q.row(r.Context(), `SELECT operator_name, operator_key_hash, expires_at FROM operator_sessions
		WHERE token_hash = ? AND expires_at > ?`, tokenHash, now.Unix()).Scan(&name, &keyHash, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return principal{}, unauthorized
	}
	if err != nil {
		return principal{}, err
	}
	if key := s.config.OperatorKeys[name]; key == "" || fingerprint([]byte(key)) != keyHash {
		return principal{}, unauthorized
	}
	if r.Method == http.MethodGet && r.URL.Path == "/v1/admin/me" && expires < now.Add(30*24*time.Hour).Unix() {
		if _, err := q.exec(r.Context(), "UPDATE operator_sessions SET expires_at = ? WHERE token_hash = ?", now.Add(operatorSessionLifetime).Unix(), tokenHash); err != nil {
			return principal{}, err
		}
		http.SetCookie(w, operatorSessionCookie(r, cookie.Value, int(operatorSessionLifetime/time.Second)))
	}
	return principal{Subject: name}, nil
}

func (s *Server) endOperatorSession(w http.ResponseWriter, r *http.Request, p principal) error {
	if err := operatorOrigin.Check(r); err != nil {
		return fail(http.StatusForbidden, "cross_origin", "operator requests must originate from the console")
	}
	if cookie, err := r.Cookie(operatorCookie); err == nil {
		_, err = s.store.read().exec(r.Context(), "DELETE FROM operator_sessions WHERE token_hash = ? AND operator_name = ?",
			fingerprint([]byte(cookie.Value)), p.Subject)
		if err != nil {
			return err
		}
	}
	http.SetCookie(w, operatorSessionCookie(r, "", -1))
	w.WriteHeader(http.StatusNoContent)
	return nil
}
