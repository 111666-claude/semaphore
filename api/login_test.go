package api

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/gorilla/mux"
	"github.com/gorilla/securecookie"
	"github.com/semaphoreui/semaphore/pkg/tz"
	"github.com/semaphoreui/semaphore/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
)

func TestEmailVerifiedClaim(t *testing.T) {
	tests := []struct {
		name          string
		claims        map[string]any
		expectedValue bool
		expectedPres  bool
	}{
		{"bool true", map[string]any{"email_verified": true}, true, true},
		{"bool false", map[string]any{"email_verified": false}, false, true},
		{"string true", map[string]any{"email_verified": "true"}, true, true},
		{"string false", map[string]any{"email_verified": "false"}, false, true},
		{"absent claim", map[string]any{"email": "x@y.z"}, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			value, present := emailVerifiedClaim(tt.claims)
			assert.Equal(t, tt.expectedValue, value)
			assert.Equal(t, tt.expectedPres, present)
		})
	}
}

func TestResolveEmailVerified(t *testing.T) {
	tests := []struct {
		name     string
		claims   map[string]any
		require  bool
		expected bool
	}{
		// require_verified_email off (default): absent claim is trusted, but an
		// explicit email_verified=false must NOT be trusted (takeover guard).
		{"off, absent claim trusted", map[string]any{"email": "x@y.z"}, false, true},
		{"off, explicit true", map[string]any{"email_verified": true}, false, true},
		{"off, explicit false not trusted", map[string]any{"email_verified": false}, false, false},
		{"off, string false not trusted", map[string]any{"email_verified": "false"}, false, false},
		// require_verified_email on: claim must be explicitly present and true.
		{"on, absent claim not trusted", map[string]any{"email": "x@y.z"}, true, false},
		{"on, explicit true", map[string]any{"email_verified": true}, true, true},
		{"on, explicit false", map[string]any{"email_verified": false}, true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			provider := util.OidcProvider{RequireVerifiedEmail: tt.require}
			assert.Equal(t, tt.expected, resolveEmailVerified(tt.claims, provider))
		})
	}
}

func TestParseClaim(t *testing.T) {
	claims := map[string]any{
		"username": "fiftin",
		"email":    "",
		"id":       1234567,
	}

	res, ok := parseClaim("email | {{ .id }}@test.com", claims)

	assert.True(t, ok, "parseClaim should succeed")
	assert.Equal(t, "1234567@test.com", res, "Result should be formatted correctly")
}

func TestParseClaim2(t *testing.T) {
	claims := map[string]any{
		"username": "fiftin",
		"email":    "",
		"id":       1234567,
	}

	res, ok := parseClaim("username", claims)

	assert.True(t, ok, "parseClaim should succeed")
	assert.Equal(t, claims["username"], res, "Result should match username claim")
}

func TestParseClaim3(t *testing.T) {
	claims := map[string]any{
		"username": "fiftin",
		"email":    "",
		"id":       1234567,
	}

	_, ok := parseClaim("email", claims)

	assert.False(t, ok, "parseClaim should fail for empty email")
}

func TestParseClaim4(t *testing.T) {
	claims := map[string]any{
		"username": "fiftin",
		"email":    "",
		"id":       1234567,
	}

	_, ok := parseClaim("|", claims)

	assert.False(t, ok, "parseClaim should fail for invalid pattern")
}

func TestParseClaim5(t *testing.T) {
	claims := map[string]any{
		"username": "fiftin",
		"email":    "",
		"id":       123456757343.0,
	}

	prepareClaims(claims)

	res, ok := parseClaim("{{ .id }}", claims)

	assert.True(t, ok, "parseClaim should succeed")
	assert.Equal(t, "123456757343", res, "Result should match formatted ID")
}

func TestIsSecureWebHost(t *testing.T) {
	orig := util.WebHostURL
	defer func() { util.WebHostURL = orig }()

	tests := []struct {
		name     string
		webHost  string
		expected bool
	}{
		{"https host is secure", "https://semaphore.example.com", true},
		{"http host is not secure", "http://semaphore.example.com:3000", false},
		{"nil host is not secure", "", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.webHost == "" {
				util.WebHostURL = nil
			} else {
				u, err := url.Parse(tt.webHost)
				require.NoError(t, err)
				util.WebHostURL = u
			}

			assert.Equal(t, tt.expected, isSecureWebHost())
		})
	}
}

func setupPkceTest(t *testing.T) {
	t.Helper()
	config, cookie := util.Config, util.Cookie
	t.Cleanup(func() {
		util.Config = config
		util.Cookie = cookie
	})
	util.Config = &util.ConfigType{
		Mfa: &util.MultifactorAuthConfig{Totp: &util.TotpConfig{}},
	}
	util.Cookie = securecookie.New(securecookie.GenerateRandomKey(32), nil)
}

func TestGenerateStateOauthCookie(t *testing.T) {
	setupPkceTest(t)
	w := httptest.NewRecorder()
	returnPath := "/dashboard"

	stateStr, verifier := generateStateOauthCookie(w, "corp", returnPath, false)

	// Test 1: Verify returned state is valid base64
	stateBytes, err := base64.URLEncoding.DecodeString(stateStr)
	assert.NoError(t, err, "Returned state should be valid base64")

	// Test 2: Verify state contains valid JSON
	var state oAuthState
	err = json.Unmarshal(stateBytes, &state)
	assert.NoError(t, err, "State should contain valid JSON")

	// Test 3: Verify return path is preserved
	assert.Equal(t, returnPath, state.Return, "Return path should be preserved")

	// Test 4: Verify CSRF token is not empty
	assert.NotEmpty(t, state.Csrf, "CSRF token should not be empty")

	// Test 5: Verify CSRF token is valid base64
	_, err = base64.URLEncoding.DecodeString(state.Csrf)
	assert.NoError(t, err, "CSRF token should be valid base64")

	// Test 6: The state carries the PKCE cookie reference.
	assert.NotEmpty(t, state.ID, "State should reference a PKCE cookie")

	// Test 7: Verify cookie is set
	cookies := w.Result().Cookies()
	assert.NotEmpty(t, cookies, "At least one cookie should be set")

	// Test 8: Verify the per-attempt PKCE cookie exists
	var pkceCookie *http.Cookie
	for _, cookie := range cookies {
		if cookie.Name == pkceCookieName(state.ID) {
			pkceCookie = cookie
			break
		}
	}
	assert.NotNil(t, pkceCookie, "Per-attempt PKCE cookie should be set")

	// Test 9: The cookie value is signed, never the raw verifier.
	assert.NotEqual(t, verifier, pkceCookie.Value)

	// Test 10: The signed payload round-trips and is bound to this state
	// and provider.
	var pkce oidcPkceData
	require.NoError(t, util.Cookie.Decode(pkceCookie.Name, pkceCookie.Value, &pkce))
	assert.Equal(t, state.ID, pkce.StateID)
	assert.Equal(t, "corp", pkce.Provider)
	assert.Equal(t, verifier, pkce.Verifier)
	assert.Greater(t, pkce.Expires, tz.Now().Unix())

	// Test 11: The verifier is a fresh RFC 7636 S256 verifier (43 chars).
	assert.Len(t, verifier, 43)
	assert.Len(t, oauth2.S256ChallengeFromVerifier(verifier), 43)
}

func TestGenerateStateOauthCookieEmptyReturnPath(t *testing.T) {
	setupPkceTest(t)
	w := httptest.NewRecorder()
	returnPath := ""

	stateStr, _ := generateStateOauthCookie(w, "corp", returnPath, false)

	// Decode and verify state
	stateBytes, err := base64.URLEncoding.DecodeString(stateStr)
	assert.NoError(t, err, "Returned state should be valid base64")

	var state oAuthState
	err = json.Unmarshal(stateBytes, &state)
	assert.NoError(t, err, "State should contain valid JSON")

	// Verify empty return path is preserved
	assert.Empty(t, state.Return, "Return path should be empty")
}

func TestOidcLoginLinkMode(t *testing.T) {
	origConfig := util.Config
	defer func() { util.Config = origConfig }()
	util.Config = &util.ConfigType{
		OidcProviders: map[string]util.OidcProvider{"test": {}},
	}

	tests := []struct {
		name     string
		method   string
		expected int
	}{
		// CSRF protection: SameSite=Lax sends the session cookie on top-level
		// cross-site GET navigations, so link mode must reject GET.
		{"GET link is rejected", http.MethodGet, http.StatusMethodNotAllowed},
		{"POST link without session is unauthorized", http.MethodPost, http.StatusUnauthorized},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, "/api/auth/oidc/test/login?link=1", nil)
			req = mux.SetURLVars(req, map[string]string{"provider": "test"})
			w := httptest.NewRecorder()

			oidcLogin(w, req)

			assert.Equal(t, tt.expected, w.Code)
		})
	}
}

func TestGenerateStateOauthCookieUniqueness(t *testing.T) {
	setupPkceTest(t)
	// Generate two states and verify they have different CSRF tokens
	w1 := httptest.NewRecorder()
	w2 := httptest.NewRecorder()

	state1Str, verifier1 := generateStateOauthCookie(w1, "corp", "/path1", false)
	state2Str, verifier2 := generateStateOauthCookie(w2, "corp", "/path2", false)

	// Decode states
	state1Bytes, err1 := base64.URLEncoding.DecodeString(state1Str)
	state2Bytes, err2 := base64.URLEncoding.DecodeString(state2Str)
	assert.NoError(t, err1, "First state should be valid base64")
	assert.NoError(t, err2, "Second state should be valid base64")

	var state1, state2 oAuthState
	err1 = json.Unmarshal(state1Bytes, &state1)
	err2 = json.Unmarshal(state2Bytes, &state2)
	assert.NoError(t, err1, "First state should be valid JSON")
	assert.NoError(t, err2, "Second state should be valid JSON")

	// Verify CSRF tokens are different
	assert.NotEqual(t, state1.Csrf, state2.Csrf, "Multiple calls should generate different CSRF tokens")

	// Verify states are different
	assert.NotEqual(t, state1Str, state2Str, "Multiple calls should generate different state strings")

	// Each attempt gets its own verifier and its own cookie, so two login
	// pages open in the same browser cannot share a verifier.
	assert.NotEqual(t, verifier1, verifier2)
	assert.NotEqual(t, state1.ID, state2.ID)
	assert.NotEqual(t, pkceCookieName(state1.ID), pkceCookieName(state2.ID))
}

// Without web_host the redirect must stay rooted at the web root.
func TestOidcSuccessRedirectURL(t *testing.T) {
	tests := []struct {
		name         string
		webHost      string
		redirectPath string
		expected     string
	}{
		{"no web host keeps the path absolute", "", "/auth/login", "/auth/login"},
		{"no web host adds the missing leading slash", "", "project/1", "/project/1"},
		{"no web host with root path", "", "/", "/"},
		{"web host is prepended", "http://localhost:3000", "/auth/login", "http://localhost:3000/auth/login"},
		{"web host with sub path", "http://localhost:3000/semaphore", "/project/1", "http://localhost:3000/semaphore/project/1"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := oidcSuccessRedirectURL(tt.webHost, tt.redirectPath)

			require.NoError(t, err)
			assert.Equal(t, tt.expected, res)
			assert.NotEmpty(t, res)
		})
	}
}

// The browser must not resolve the redirect against the callback path.
func TestOidcSuccessRedirectURL_NotRelative(t *testing.T) {
	callback, err := url.Parse("http://semaphore.example.com/api/auth/oidc/pocketid/redirect")
	require.NoError(t, err)

	res, err := oidcSuccessRedirectURL("", "/auth/login")
	require.NoError(t, err)

	location, err := url.Parse(res)
	require.NoError(t, err)

	assert.Equal(t,
		"http://semaphore.example.com/auth/login",
		callback.ResolveReference(location).String(),
		"the browser must not resolve the redirect against the callback path")
}
