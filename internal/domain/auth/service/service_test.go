package service

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"github.com/mipecx/rrt_system/backend/internal/config"
	"github.com/mipecx/rrt_system/backend/internal/domain/auth/model"
)

const testSecret = "test-secret-that-is-long-enough-for-hs256"

// fakeRepo is an in-memory repository.Repository.
type fakeRepo struct {
	mu       sync.Mutex
	otps     map[string]string
	refresh  map[string]uuid.UUID
	users    map[string]*model.User // by phone
	attempts map[string]int64
	resets   []string
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{
		otps:     map[string]string{},
		refresh:  map[string]uuid.UUID{},
		users:    map[string]*model.User{},
		attempts: map[string]int64{},
	}
}

func (r *fakeRepo) GetOTP(_ context.Context, phone string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.otps[phone], nil
}

func (r *fakeRepo) SaveOTP(_ context.Context, phone, code string, _ time.Duration) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.otps[phone] = code
	return nil
}

func (r *fakeRepo) DeleteOTP(_ context.Context, phone string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.otps, phone)
	return nil
}

func (r *fakeRepo) GetRefreshToken(_ context.Context, token string) (uuid.UUID, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.refresh[token], nil
}

func (r *fakeRepo) SaveRefreshToken(_ context.Context, userID uuid.UUID, token string, _ time.Duration) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refresh[token] = userID
	return nil
}

func (r *fakeRepo) DeleteRefreshToken(_ context.Context, token string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.refresh, token)
	return nil
}

func (r *fakeRepo) CreateUser(_ context.Context, u *model.User) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.users[u.Phone] = u
	return nil
}

func (r *fakeRepo) GetByPhone(_ context.Context, phone string) (*model.User, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.users[phone], nil
}

func (r *fakeRepo) GetByID(_ context.Context, id uuid.UUID) (*model.User, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, u := range r.users {
		if u.ID == id {
			return u, nil
		}
	}
	return nil, nil
}

func (r *fakeRepo) IncrementAttempt(_ context.Context, key string, _ time.Duration) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.attempts[key]++
	return r.attempts[key], nil
}

func (r *fakeRepo) ResetAttempt(_ context.Context, key string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.attempts, key)
	r.resets = append(r.resets, key)
	return nil
}

type fakeSMS struct {
	sent []string
	err  error
}

func (s *fakeSMS) Send(_ context.Context, to, body string) error {
	s.sent = append(s.sent, to+": "+body)
	return s.err
}

type testEnv struct {
	svc  Service
	repo *fakeRepo
	sms  *fakeSMS
	logs *bytes.Buffer
}

func newTestEnv(t *testing.T, isDev bool) testEnv {
	t.Helper()
	repo := newFakeRepo()
	sms := &fakeSMS{}
	logs := &bytes.Buffer{}
	cfg := config.JWTConfig{Secret: testSecret, AccessTokenTTL: 15 * time.Minute, RefreshTokenTTL: 24 * time.Hour}
	log := slog.New(slog.NewTextHandler(logs, nil))
	return testEnv{svc: NewService(repo, cfg, log, sms, isDev), repo: repo, sms: sms, logs: logs}
}

func (e testEnv) addUser(t *testing.T, phone, password string, role model.Role) *model.User {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	u := &model.User{ID: uuid.New(), Phone: phone, PasswordHash: string(hash), Role: role}
	e.repo.users[phone] = u
	return u
}

func parseClaims(t *testing.T, token string) jwt.MapClaims {
	t.Helper()
	claims := jwt.MapClaims{}
	parsed, err := jwt.ParseWithClaims(token, claims, func(*jwt.Token) (any, error) { return []byte(testSecret), nil })
	if err != nil || !parsed.Valid {
		t.Fatalf("token does not verify with the configured secret: %v", err)
	}
	return claims
}

func TestLogin_Success(t *testing.T) {
	env := newTestEnv(t, false)
	user := env.addUser(t, "+66000000001", "password123", model.RoleDispatcher)

	tokens, err := env.svc.Login(context.Background(), model.LoginRequest{Phone: user.Phone, Password: "password123"})
	if err != nil {
		t.Fatalf("Login() error = %v", err)
	}

	claims := parseClaims(t, tokens.AccessToken)
	if claims["uuid"] != user.ID.String() || claims["role"] != "dispatcher" {
		t.Errorf("access token claims = %v, want uuid %s and role dispatcher", claims, user.ID)
	}
	exp, _ := claims.GetExpirationTime()
	if ttl := time.Until(exp.Time); ttl < 14*time.Minute || ttl > 15*time.Minute {
		t.Errorf("access token expires in %v, want ~15m", ttl)
	}
	if env.repo.refresh[tokens.RefreshToken] != user.ID {
		t.Error("refresh token was not stored for the user")
	}
	if len(env.repo.resets) != 1 || env.repo.resets[0] != "rate:login:"+user.Phone {
		t.Errorf("login rate limit was not reset, resets = %v", env.repo.resets)
	}
}

func TestLogin_InvalidCredentials(t *testing.T) {
	env := newTestEnv(t, false)
	env.addUser(t, "+66000000001", "password123", model.RoleTourist)

	cases := map[string]model.LoginRequest{
		"wrong password": {Phone: "+66000000001", Password: "nope"},
		"unknown phone":  {Phone: "+66999999999", Password: "password123"},
	}
	for name, req := range cases {
		t.Run(name, func(t *testing.T) {
			tokens, err := env.svc.Login(context.Background(), req)
			if err == nil || err.Error() != "invalid credentials" {
				t.Fatalf("Login() = %v, %v; want invalid credentials", tokens, err)
			}
		})
	}
	if len(env.repo.refresh) != 0 {
		t.Error("failed logins must not create sessions")
	}
}

func TestLogin_RateLimited(t *testing.T) {
	env := newTestEnv(t, false)
	env.addUser(t, "+66000000001", "password123", model.RoleTourist)
	ctx := context.Background()

	for range loginAttemptLimit {
		_, _ = env.svc.Login(ctx, model.LoginRequest{Phone: "+66000000001", Password: "wrong"})
	}
	_, err := env.svc.Login(ctx, model.LoginRequest{Phone: "+66000000001", Password: "password123"})
	if !errors.Is(err, ErrTooManyRequests) {
		t.Fatalf("Login() after %d failures = %v, want ErrTooManyRequests", loginAttemptLimit, err)
	}
}

func TestRequestOTP_Dev(t *testing.T) {
	env := newTestEnv(t, true)

	if err := env.svc.RequestOTP(context.Background(), "+66000000001"); err != nil {
		t.Fatalf("RequestOTP() error = %v", err)
	}
	if got := env.repo.otps["+66000000001"]; got != "000000" {
		t.Errorf("dev OTP = %q, want 000000", got)
	}
	if len(env.sms.sent) != 1 || !strings.Contains(env.sms.sent[0], "000000") {
		t.Errorf("SMS sent = %v, want one message with the code", env.sms.sent)
	}
}

func TestRequestOTP_Production(t *testing.T) {
	env := newTestEnv(t, false)

	if err := env.svc.RequestOTP(context.Background(), "+66000000001"); err != nil {
		t.Fatalf("RequestOTP() error = %v", err)
	}
	code := env.repo.otps["+66000000001"]
	if len(code) != 6 || code < "100000" || code > "999999" {
		t.Errorf("OTP = %q, want 6 digits from 100000 to 999999", code)
	}
	if strings.Contains(env.logs.String(), code) {
		t.Error("OTP code must not be written to logs outside dev")
	}
}

func TestRequestOTP_SMSFailureIsNotFatal(t *testing.T) {
	env := newTestEnv(t, false)
	env.sms.err = errors.New("gateway down")

	if err := env.svc.RequestOTP(context.Background(), "+66000000001"); err != nil {
		t.Fatalf("RequestOTP() error = %v, want nil: the code is saved and can be resent", err)
	}
	if env.repo.otps["+66000000001"] == "" {
		t.Error("OTP was not saved")
	}
}

func TestRequestOTP_RateLimited(t *testing.T) {
	env := newTestEnv(t, true)
	ctx := context.Background()

	for range otpAttemptLimit {
		if err := env.svc.RequestOTP(ctx, "+66000000001"); err != nil {
			t.Fatalf("RequestOTP() error = %v", err)
		}
	}
	if err := env.svc.RequestOTP(ctx, "+66000000001"); !errors.Is(err, ErrTooManyRequests) {
		t.Fatalf("RequestOTP() over the limit = %v, want ErrTooManyRequests", err)
	}
}

func TestVerifyOTP(t *testing.T) {
	ctx := context.Background()

	t.Run("wrong code", func(t *testing.T) {
		env := newTestEnv(t, true)
		env.repo.otps["+66000000001"] = "123456"
		if _, err := env.svc.VerifyOTP(ctx, "+66000000001", "654321"); err == nil {
			t.Fatal("VerifyOTP() with a wrong code succeeded")
		}
		if env.repo.otps["+66000000001"] == "" {
			t.Error("a wrong code must not consume the OTP")
		}
	})

	t.Run("existing user gets a session", func(t *testing.T) {
		env := newTestEnv(t, true)
		user := env.addUser(t, "+66000000001", "password123", model.RoleRRT)
		env.repo.otps[user.Phone] = "123456"

		tokens, err := env.svc.VerifyOTP(ctx, user.Phone, "123456")
		if err != nil {
			t.Fatalf("VerifyOTP() error = %v", err)
		}
		if parseClaims(t, tokens.AccessToken)["role"] != "rrt" {
			t.Error("access token has the wrong role")
		}
		if _, ok := env.repo.otps[user.Phone]; ok {
			t.Error("OTP must be single-use")
		}
	})

	t.Run("new phone gets an empty pair to continue registration", func(t *testing.T) {
		env := newTestEnv(t, true)
		env.repo.otps["+66000000002"] = "123456"

		tokens, err := env.svc.VerifyOTP(ctx, "+66000000002", "123456")
		if err != nil || tokens.AccessToken != "" {
			t.Fatalf("VerifyOTP() = %+v, %v; want empty tokens and no error", tokens, err)
		}
	})
}

func TestRegister(t *testing.T) {
	ctx := context.Background()
	req := model.RegisterRequest{Phone: "+66000000003", Code: "123456", Password: "secret1", FullName: "Liam", Role: "tourist"}

	t.Run("success", func(t *testing.T) {
		env := newTestEnv(t, true)
		env.repo.otps[req.Phone] = req.Code

		tokens, err := env.svc.Register(ctx, req)
		if err != nil {
			t.Fatalf("Register() error = %v", err)
		}
		u := env.repo.users[req.Phone]
		if u == nil || u.Role != model.RoleTourist || u.Fullname != "Liam" {
			t.Fatalf("stored user = %+v", u)
		}
		if bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte("secret1")) != nil {
			t.Error("password is not stored as a bcrypt hash of the input")
		}
		if parseClaims(t, tokens.AccessToken)["uuid"] != u.ID.String() {
			t.Error("access token is not issued for the new user")
		}
		if _, ok := env.repo.otps[req.Phone]; ok {
			t.Error("OTP must be consumed by registration")
		}
	})

	t.Run("wrong code", func(t *testing.T) {
		env := newTestEnv(t, true)
		env.repo.otps[req.Phone] = "000000"
		if _, err := env.svc.Register(ctx, req); err == nil {
			t.Fatal("Register() with a wrong code succeeded")
		}
		if len(env.repo.users) != 0 {
			t.Error("user created despite the wrong code")
		}
	})

	t.Run("phone already registered", func(t *testing.T) {
		env := newTestEnv(t, true)
		env.addUser(t, req.Phone, "x", model.RoleTourist)
		env.repo.otps[req.Phone] = req.Code
		if _, err := env.svc.Register(ctx, req); err == nil {
			t.Fatal("Register() for an existing phone succeeded")
		}
	})
}

func TestRefreshToken_Rotates(t *testing.T) {
	env := newTestEnv(t, false)
	ctx := context.Background()
	user := env.addUser(t, "+66000000001", "password123", model.RoleDispatcher)

	first, err := env.svc.Login(ctx, model.LoginRequest{Phone: user.Phone, Password: "password123"})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond) // tokens embed second-resolution timestamps

	second, err := env.svc.RefreshToken(ctx, first.RefreshToken)
	if err != nil {
		t.Fatalf("RefreshToken() error = %v", err)
	}
	if second.RefreshToken == first.RefreshToken {
		t.Fatal("refresh token was not rotated")
	}
	if _, err := env.svc.RefreshToken(ctx, first.RefreshToken); err == nil {
		t.Error("the old refresh token still works after rotation")
	}
	if env.repo.refresh[second.RefreshToken] != user.ID {
		t.Error("new refresh token is not stored")
	}
}

func TestLogout(t *testing.T) {
	env := newTestEnv(t, false)
	env.repo.refresh["tok"] = uuid.New()

	if err := env.svc.Logout(context.Background(), "tok"); err != nil {
		t.Fatalf("Logout() error = %v", err)
	}
	if _, ok := env.repo.refresh["tok"]; ok {
		t.Error("session still exists after logout")
	}
}
