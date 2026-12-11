package config

import (
	"strings"
	"testing"
	"time"
)

func validConfig() *Config {
	return &Config{
		Env: "production",
		DB:  DBConfig{User: "rrt", Password: "pw", Name: "rrt"},
		JWT: JWTConfig{
			Secret:          strings.Repeat("s", 32),
			AccessTokenTTL:  15 * time.Minute,
			RefreshTokenTTL: 240 * time.Hour,
		},
	}
}

func TestValidate(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(c *Config)
		wantErr string
	}{
		{"valid production config", func(*Config) {}, ""},
		{"missing secret in production", func(c *Config) { c.JWT.Secret = "" }, "JWT_SECRET is required"},
		{"default secret in production", func(c *Config) { c.JWT.Secret = "secret" }, "must not be the default"},
		{"short secret in production", func(c *Config) { c.JWT.Secret = "short" }, "at least 32 characters"},
		{"short secret is fine in dev", func(c *Config) { c.Env = "local"; c.JWT.Secret = "secret" }, ""},
		{"non-positive access TTL", func(c *Config) { c.JWT.AccessTokenTTL = 0 }, "JWT_ACCESS_TTL must be positive"},
		{"refresh shorter than access", func(c *Config) { c.JWT.RefreshTokenTTL = time.Minute }, "greater than JWT_ACCESS_TTL"},
		{"missing database credentials", func(c *Config) { c.DB.Password = "" }, "PostgreSQL"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := validConfig()
			tc.mutate(c)
			err := c.validate()
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("validate() = %v, want nil", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("validate() = %v, want an error containing %q", err, tc.wantErr)
			}
		})
	}
}

func TestEnvHelpers(t *testing.T) {
	t.Setenv("TEST_ORIGINS", " http://a.test , ,http://b.test")
	if got := getEnvSlice("TEST_ORIGINS", nil); len(got) != 2 || got[0] != "http://a.test" || got[1] != "http://b.test" {
		t.Errorf("getEnvSlice() = %q", got)
	}
	if got := getEnvSlice("TEST_UNSET_SLICE", []string{"x"}); len(got) != 1 || got[0] != "x" {
		t.Errorf("getEnvSlice() default = %q", got)
	}

	t.Setenv("TEST_TTL", "90s")
	if got := getEnvDuration("TEST_TTL", time.Minute); got != 90*time.Second {
		t.Errorf("getEnvDuration() = %v, want 90s", got)
	}
	t.Setenv("TEST_TTL_BAD", "soon")
	if got := getEnvDuration("TEST_TTL_BAD", time.Minute); got != time.Minute {
		t.Errorf("getEnvDuration() with an invalid value = %v, want the default", got)
	}
}
