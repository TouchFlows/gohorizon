package auth

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"testing"
)

// issuedCSRF runs IssueCSRF against a plain-HTTP request and returns the cookie it set.
func issuedCSRF(t *testing.T, store *Store) *http.Cookie {
	t.Helper()
	recorder := httptest.NewRecorder()
	store.IssueCSRF(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/session", nil))
	for _, cookie := range recorder.Result().Cookies() {
		if cookie.Name == CSRFCookie {
			return cookie
		}
	}
	t.Fatalf("IssueCSRF set no %s cookie", CSRFCookie)
	return nil
}

func TestIssuedCSRFCookieIsReadableByTheDashboardAndSameSite(t *testing.T) {
	// The dashboard has to read the cookie to echo it back, so it cannot be HttpOnly. It is
	// SameSite=Lax like the session, so another site's request does not carry it.
	store := newTestStore(t, nil)
	cookie := issuedCSRF(t, store)

	if cookie.HttpOnly {
		t.Error("CSRF cookie is HttpOnly, so the dashboard could not echo it back")
	}
	if cookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("SameSite = %v, want Lax", cookie.SameSite)
	}
	if cookie.Path != "/" {
		t.Errorf("Path = %q, want /", cookie.Path)
	}
	if cookie.MaxAge != int(store.ttl.Seconds()) {
		t.Errorf("MaxAge = %d, want the session lifetime %d", cookie.MaxAge, int(store.ttl.Seconds()))
	}
	if cookie.Secure {
		t.Error("Secure set on a plain-HTTP request, so the browser would drop it")
	}
}

func TestIssuedCSRFTokenIsThirtyTwoRandomBytes(t *testing.T) {
	// A predictable or short token would make the double-submit check forgeable, so the token is
	// the 32 bytes the comment promises, base64url without padding.
	store := newTestStore(t, nil)
	first := issuedCSRF(t, store).Value
	second := issuedCSRF(t, store).Value

	decoded, err := base64.RawURLEncoding.DecodeString(first)
	if err != nil {
		t.Fatalf("token %q is not unpadded base64url: %v", first, err)
	}
	if len(decoded) != 32 {
		t.Errorf("token decodes to %d bytes, want 32", len(decoded))
	}
	if first == second {
		t.Error("two issued tokens are identical")
	}
}

func TestVerifyCSRFAcceptsTheTokenItsCookieCarries(t *testing.T) {
	store := newTestStore(t, nil)
	cookie := issuedCSRF(t, store)

	request := httptest.NewRequest(http.MethodPost, "/api/v1/admin", nil)
	request.AddCookie(cookie)
	request.Header.Set(CSRFHeader, cookie.Value)

	if !store.VerifyCSRF(request) {
		t.Error("a request echoing its cookie was refused")
	}
}

func TestVerifyCSRFRefusesEveryRequestThatCannotProveTheToken(t *testing.T) {
	// A form on another site can neither read the cookie nor set the header, so each missing
	// or wrong half must fail on its own.
	store := newTestStore(t, nil)
	cookie := issuedCSRF(t, store)

	cases := []struct {
		name   string
		cookie *http.Cookie
		header string
	}{
		{name: "no cookie", cookie: nil, header: cookie.Value},
		{name: "empty cookie", cookie: &http.Cookie{Name: CSRFCookie, Value: ""}, header: ""},
		{name: "cookie but no header", cookie: cookie, header: ""},
		{name: "header that does not match", cookie: cookie, header: "forged"},
		{name: "header that is a prefix of the token", cookie: cookie, header: cookie.Value[:10]},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/api/v1/admin", nil)
			if tc.cookie != nil {
				request.AddCookie(tc.cookie)
			}
			if tc.header != "" {
				request.Header.Set(CSRFHeader, tc.header)
			}
			if store.VerifyCSRF(request) {
				t.Error("request was accepted without proving the token")
			}
		})
	}
}
