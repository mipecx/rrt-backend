package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

var secret = []byte("test-secret-that-is-long-enough-for-hs256")

func sign(t *testing.T, method jwt.SigningMethod, key any, claims jwt.MapClaims) string {
	t.Helper()
	s, err := jwt.NewWithClaims(method, claims).SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func validClaims() jwt.MapClaims {
	return jwt.MapClaims{"uuid": "user-1", "role": "dispatcher", "exp": time.Now().Add(time.Minute).Unix()}
}

func TestAuth(t *testing.T) {
	expired := validClaims()
	expired["exp"] = time.Now().Add(-time.Minute).Unix()
	noRole := validClaims()
	delete(noRole, "role")

	cases := []struct {
		name   string
		header string
		want   int
	}{
		{"valid token", "Bearer " + sign(t, jwt.SigningMethodHS256, secret, validClaims()), http.StatusOK},
		{"no header", "", http.StatusUnauthorized},
		{"wrong scheme", "Basic " + sign(t, jwt.SigningMethodHS256, secret, validClaims()), http.StatusUnauthorized},
		{"wrong secret", "Bearer " + sign(t, jwt.SigningMethodHS256, []byte("other-secret"), validClaims()), http.StatusUnauthorized},
		{"unsigned token", "Bearer " + sign(t, jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType, validClaims()), http.StatusUnauthorized},
		{"expired", "Bearer " + sign(t, jwt.SigningMethodHS256, secret, expired), http.StatusUnauthorized},
		{"missing role claim", "Bearer " + sign(t, jwt.SigningMethodHS256, secret, noRole), http.StatusUnauthorized},
		{"garbage", "Bearer not-a-jwt", http.StatusUnauthorized},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotID, gotRole string
			next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotID, gotRole = GetUserID(r), GetUserRole(r)
			})
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			if tc.header != "" {
				req.Header.Set("Authorization", tc.header)
			}
			rec := httptest.NewRecorder()

			Auth(secret)(next).ServeHTTP(rec, req)

			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, tc.want, rec.Body)
			}
			if tc.want == http.StatusOK && (gotID != "user-1" || gotRole != "dispatcher") {
				t.Errorf("context user = %q/%q, want user-1/dispatcher", gotID, gotRole)
			}
			if tc.want != http.StatusOK && gotID != "" {
				t.Error("next handler ran for a rejected request")
			}
		})
	}
}

func TestRequireRole(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	handler := Auth(secret)(RequireRole("dispatcher", "rrt")(ok))

	for role, want := range map[string]int{"dispatcher": 200, "rrt": 200, "tourist": 403} {
		claims := validClaims()
		claims["role"] = role
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Authorization", "Bearer "+sign(t, jwt.SigningMethodHS256, secret, claims))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("role %s: status = %d, want %d", role, rec.Code, want)
		}
	}
}
