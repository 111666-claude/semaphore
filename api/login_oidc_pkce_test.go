package api

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/gorilla/mux"
	"github.com/gorilla/securecookie"
	"github.com/semaphoreui/semaphore/api/helpers"
	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/db/sql"
	"github.com/semaphoreui/semaphore/pkg/random"
	"github.com/semaphoreui/semaphore/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
)

// fakeOidcServer is a minimal local OIDC provider used to prove that Semaphore
// sends an S256 code_challenge at /authorize and the matching code_verifier at
// /token. It records every challenge and verifier it sees and enforces RFC 7636
// binding itself, so a wrong or replayed verifier is rejected by the provider
// as well as by Semaphore.
type fakeOidcServer struct {
	*httptest.Server

	mu sync.Mutex

	// code -> challenge recorded at /authorize.
	challenges map[string]string
	// code -> verifier received at /token.
	verifiers map[string][]string
	// every verifier value, in arrival order.
	allVerifiers []string
	// codes which have already been exchanged once.
	exchanged map[string]bool
	// codes whose exchange request passed PKCE verification.
	accepted map[string]bool
	// authorize attempts in arrival order.
	authorizeCount int
}

func newFakeOidcServer(t *testing.T) *fakeOidcServer {
	t.Helper()

	s := &fakeOidcServer{
		challenges: map[string]string{},
		verifiers:  map[string][]string{},
		exchanged:  map[string]bool{},
		accepted:   map[string]bool{},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", s.handleDiscovery)
	mux.HandleFunc("/authorize", s.handleAuthorize)
	mux.HandleFunc("/token", s.handleToken)
	mux.HandleFunc("/userinfo", s.handleUserInfo)

	s.Server = httptest.NewServer(mux)
	t.Cleanup(s.Server.Close)
	return s
}

func (s *fakeOidcServer) handleDiscovery(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"issuer":                                s.URL,
		"authorization_endpoint":                s.URL + "/authorize",
		"token_endpoint":                        s.URL + "/token",
		"userinfo_endpoint":                     s.URL + "/userinfo",
		"jwks_uri":                              s.URL + "/jwks",
		"response_types_supported":              []string{"code"},
		"subject_types_supported":               []string{"public"},
		"id_token_signing_alg_values_supported": []string{"RS256"},
	})
}

func (s *fakeOidcServer) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()

	if q.Get("code_challenge_method") != "S256" {
		http.Error(w, "code_challenge_method must be S256", http.StatusBadRequest)
		return
	}
	challenge := q.Get("code_challenge")
	if challenge == "" {
		http.Error(w, "code_challenge is required", http.StatusBadRequest)
		return
	}

	code := "code-" + random.String(16)

	s.mu.Lock()
	s.authorizeCount++
	s.challenges[code] = challenge
	s.mu.Unlock()

	redirect := q.Get("redirect_uri")
	u, err := url.Parse(redirect)
	if err != nil {
		http.Error(w, "bad redirect_uri", http.StatusBadRequest)
		return
	}
	values := u.Query()
	values.Set("code", code)
	values.Set("state", q.Get("state"))
	u.RawQuery = values.Encode()

	w.Header().Set("Location", u.String())
	w.WriteHeader(http.StatusFound)
}

func (s *fakeOidcServer) handleToken(w http.ResponseWriter, r *http.Request) {
	requireNoErr := func(err error) {
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
		}
	}
	requireNoErr(r.ParseForm())

	code := r.PostForm.Get("code")
	verifier := r.PostForm.Get("code_verifier")

	s.mu.Lock()
	defer s.mu.Unlock()

	s.verifiers[code] = append(s.verifiers[code], verifier)
	s.allVerifiers = append(s.allVerifiers, verifier)

	// Authorization codes are single-use at the provider too.
	if s.exchanged[code] {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant", "error_description": "code already used"})
		return
	}

	challenge, ok := s.challenges[code]
	if !ok {
		http.Error(w, "unknown code", http.StatusBadRequest)
		return
	}
	if verifier == "" {
		http.Error(w, "code_verifier is required", http.StatusBadRequest)
		return
	}
	if oauth2.S256ChallengeFromVerifier(verifier) != challenge {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant", "error_description": "pkce verification failed"})
		return
	}

	s.exchanged[code] = true
	s.accepted[code] = true

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": "access-token",
		"token_type":   "Bearer",
		"expires_in":   3600,
	})
}

func (s *fakeOidcServer) handleUserInfo(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"sub":                "user-1",
		"email":              "alice@example.com",
		"email_verified":     true,
		"name":               "Alice",
		"preferred_username": "alice",
	})
}

func (s *fakeOidcServer) challengeFor(code string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.challenges[code]
}

func (s *fakeOidcServer) verifiersFor(code string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.verifiers[code]...)
}

// pkceTestEnv wires a Semaphore handler environment against the fake provider.
type pkceTestEnv struct {
	t        *testing.T
	server   *fakeOidcServer
	provider string
	store    db.Store
}

func setupPkceIntegrationTest(t *testing.T, provider string) *pkceTestEnv {
	t.Helper()

	server := newFakeOidcServer(t)

	// The store initializer replaces util.Config, so all provider and cookie
	// configuration must be applied afterwards.
	store := sql.InitConfigCreateTestStore()
	util.Config.Mfa = &util.MultifactorAuthConfig{Totp: &util.TotpConfig{}}
	// An absolute web_host makes the OAuth redirect_uri absolute, so the fake
	// IdP can redirect back to it during the test.
	util.Config.WebHost = "http://semaphore.example.local"
	util.Config.OidcProviders = map[string]util.OidcProvider{
		provider: {
			ClientID:      "client-1",
			ClientSecret:  "secret-1",
			Scopes:        []string{"openid", "email", "profile"},
			AutoDiscovery: server.URL,
		},
	}
	cookie := securecookie.New(securecookie.GenerateRandomKey(32), nil)
	util.Cookie = cookie

	t.Cleanup(func() {
		util.Config = &util.ConfigType{}
		util.Cookie = nil
	})

	return &pkceTestEnv{t: t, server: server, provider: provider, store: store}
}

// noProxyClient never uses ambient HTTP(S) proxies, which in sandboxed CI may
// not be able to reach a loopback httptest server.
var noProxyClient = &http.Client{
	Transport: &http.Transport{Proxy: nil},
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// authorizeAtProvider simulates the browser following oidcLogin's redirect to
// the IdP: it performs the fake /authorize request (which records the S256
// challenge and returns the callback Location) and gives back the callback URL.
func (e *pkceTestEnv) authorizeAtProvider(authorizeURL string) string {
	e.t.Helper()

	resp, err := noProxyClient.Get(authorizeURL)
	require.NoError(e.t, err)
	defer resp.Body.Close()
	require.Equal(e.t, http.StatusFound, resp.StatusCode, "fake IdP must accept the authorize request")
	return resp.Header.Get("Location")
}

// beginLogin drives oidcLogin and returns the Location the browser would be
// sent to together with every Set-Cookie value.
func (e *pkceTestEnv) beginLogin() (authorizeURL string, cookies []*http.Cookie) {
	e.t.Helper()

	r := httptest.NewRequest(http.MethodGet, "/api/auth/oidc/"+e.provider+"/login", nil)
	r = mux.SetURLVars(r, map[string]string{"provider": e.provider})
	w := httptest.NewRecorder()

	oidcLogin(w, r)

	require.Equal(e.t, http.StatusTemporaryRedirect, w.Code, "login should redirect to the IdP: %s", w.Body.String())
	return w.Header().Get("Location"), w.Result().Cookies()
}

// callbackRequest builds the IdP redirect back to Semaphore from the callback
// Location produced by the fake provider, carrying the supplied cookies.
func (e *pkceTestEnv) callbackRequest(callbackURL string, cookies []*http.Cookie) *http.Request {
	e.t.Helper()

	u, err := url.Parse(callbackURL)
	require.NoError(e.t, err)

	callback := u.Path + "?" + u.RawQuery

	r := httptest.NewRequest(http.MethodGet, callback, nil)
	r = mux.SetURLVars(r, map[string]string{"provider": e.provider})
	for _, c := range cookies {
		r.AddCookie(c)
	}
	return r
}

func (e *pkceTestEnv) completeCallback(callbackURL string, cookies []*http.Cookie) *httptest.ResponseRecorder {
	e.t.Helper()

	r := e.callbackRequest(callbackURL, cookies)
	r = helpers.SetContextValue(r, "store", e.store)
	r = helpers.SetContextValue(r, "role_sync", fakeRoleSync{})
	r, _ = withAuditRecorder(r)

	w := httptest.NewRecorder()
	oidcRedirect(w, r)
	return w
}

func stateFromAuthorizeURL(t *testing.T, authorizeURL string) oAuthState {
	t.Helper()
	u, err := url.Parse(authorizeURL)
	require.NoError(t, err)

	raw, err := base64.URLEncoding.DecodeString(u.Query().Get("state"))
	require.NoError(t, err)

	var state oAuthState
	require.NoError(t, json.Unmarshal(raw, &state))
	return state
}

// codeFromCallback extracts the authorization code from a fake-provider
// callback URL.
func codeFromCallback(t *testing.T, callbackURL string) string {
	t.Helper()
	u, err := url.Parse(callbackURL)
	require.NoError(t, err)
	return u.Query().Get("code")
}

// A full happy-path login: authorize carries S256 challenge, token exchange
// carries the matching verifier, and the verifier is consumed afterwards.
func TestOidcPkce_HappyPath(t *testing.T) {
	env := setupPkceIntegrationTest(t, "corp")

	authorizeURL, cookies := env.beginLogin()

	u, err := url.Parse(authorizeURL)
	require.NoError(t, err)
	q := u.Query()

	assert.Equal(t, "S256", q.Get("code_challenge_method"))
	assert.NotEmpty(t, q.Get("code_challenge"))
	assert.Len(t, q.Get("code_challenge"), 43)

	state := stateFromAuthorizeURL(t, authorizeURL)
	assert.NotEmpty(t, state.ID)

	// The browser holds exactly one PKCE cookie, named per state ID.
	var pkceCookie *http.Cookie
	for _, c := range cookies {
		if strings.HasPrefix(c.Name, "oidcpkce_") {
			pkceCookie = c
		}
	}
	require.NotNil(t, pkceCookie)
	assert.Equal(t, pkceCookieName(state.ID), pkceCookie.Name)
	assert.True(t, pkceCookie.HttpOnly)

	// The recorded challenge must be S256(verifier) from the signed cookie.
	var stored oidcPkceData
	require.NoError(t, util.Cookie.Decode(pkceCookie.Name, pkceCookie.Value, &stored))
	assert.Equal(t, env.provider, stored.Provider)
	assert.Equal(t, oauth2.S256ChallengeFromVerifier(stored.Verifier), q.Get("code_challenge"))

	code := q.Get("code")

	callbackURL := env.authorizeAtProvider(authorizeURL)
	code = codeFromCallback(t, callbackURL)
	// The provider really did record the challenge under this code.
	assert.Equal(t, q.Get("code_challenge"), env.server.challengeFor(code))

	w := env.completeCallback(callbackURL, cookies)
	require.Equal(t, http.StatusTemporaryRedirect, w.Code, "body: %s", w.Body.String())

	// Provider saw exactly one exchange, with the matching verifier.
	verifiers := env.server.verifiersFor(code)
	require.Len(t, verifiers, 1)
	assert.Equal(t, stored.Verifier, verifiers[0])

	// The verifier cookie was consumed (cleared) on success.
	var cleared bool
	for _, c := range w.Result().Cookies() {
		if c.Name == pkceCookie.Name {
			cleared = c.Value == ""
		}
	}
	assert.True(t, cleared, "PKCE cookie must be cleared after a successful callback")
}

// cookieJar mimics the browser cookies visible on the next request: applying a
// response replaces or deletes (empty value) each named cookie.
type cookieJar map[string]*http.Cookie

func (j cookieJar) apply(cookies []*http.Cookie) {
	for _, c := range cookies {
		if c.Value == "" {
			delete(j, c.Name)
		} else {
			j[c.Name] = c
		}
	}
}

func (j cookieJar) slice() []*http.Cookie {
	out := make([]*http.Cookie, 0, len(j))
	for _, c := range j {
		out = append(out, c)
	}
	return out
}

// Replaying the same callback must fail: the verifier cookie was consumed, so
// the second attempt cannot present a verifier and never reaches /token.
func TestOidcPkce_ReplayFails(t *testing.T) {
	env := setupPkceIntegrationTest(t, "corp")

	authorizeURL, cookies := env.beginLogin()
	callbackURL := env.authorizeAtProvider(authorizeURL)
	code := codeFromCallback(t, callbackURL)

	jar := cookieJar{}
	jar.apply(cookies)

	first := env.completeCallback(callbackURL, jar.slice())
	require.Equal(t, http.StatusTemporaryRedirect, first.Code, "body: %s", first.Body.String())
	// The success response consumed the PKCE cookie, exactly as a browser
	// would remove it.
	jar.apply(first.Result().Cookies())
	assert.NotContains(t, jar, cookies[0].Name)

	// Second hit, same state, but the browser no longer sends the verifier.
	second := env.completeCallback(callbackURL, jar.slice())
	assert.Equal(t, http.StatusBadRequest, second.Code)
	assert.Contains(t, second.Body.String(), "state cookie is missing")

	// Only one token exchange ever happened.
	assert.Len(t, env.server.verifiersFor(code), 1)
}

// Even an attacker who captured the pre-consumption cookie cannot reuse it:
// replaying the identical raw request still fails the second time, and the
// provider itself rejects a reused authorization code.
func TestOidcPkce_RawCookieReplayFails(t *testing.T) {
	env := setupPkceIntegrationTest(t, "corp")

	authorizeURL, cookies := env.beginLogin()
	callbackURL := env.authorizeAtProvider(authorizeURL)
	code := codeFromCallback(t, callbackURL)

	first := env.completeCallback(callbackURL, cookies)
	require.Equal(t, http.StatusTemporaryRedirect, first.Code, "body: %s", first.Body.String())

	second := env.completeCallback(callbackURL, cookies)
	assert.Equal(t, http.StatusUnauthorized, second.Code)
	assert.Contains(t, second.Body.String(), "could not exchange authorization code")

	// The replay reached the provider (verifier was sent), but every attempt
	// was rejected because authorization codes are single-use: no second token
	// was ever issued.
	assert.NotEmpty(t, env.server.verifiersFor(code))
	assert.Equal(t, 1, env.server.acceptedCount(code))
}

// acceptedCount reports how often the provider issued tokens for a code.
func (s *fakeOidcServer) acceptedCount(code string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.accepted[code] {
		return 1
	}
	return 0
}

// A verifier from one sign-in attempt must not be accepted for a different
// state, even inside the same browser (the "two login tabs" scenario).
func TestOidcPkce_CrossStateCallbackFails(t *testing.T) {
	env := setupPkceIntegrationTest(t, "corp")

	urlA, cookiesA := env.beginLogin()
	urlB, cookiesB := env.beginLogin()

	stateA := stateFromAuthorizeURL(t, urlA)
	stateB := stateFromAuthorizeURL(t, urlB)
	require.NotEqual(t, stateA.ID, stateB.ID)

	// The browser now holds two distinct per-attempt cookies.
	require.Len(t, cookiesA, 1)
	require.Len(t, cookiesB, 1)
	assert.NotEqual(t, cookiesA[0].Name, cookiesB[0].Name)

	callbackA := env.authorizeAtProvider(urlA)
	callbackB := env.authorizeAtProvider(urlB)

	// Callback of attempt A presenting only attempt B's cookie: A's state ID
	// references a cookie the browser does not have.
	mixed := env.callbackRequest(callbackA, cookiesB)
	mixed = helpers.SetContextValue(mixed, "role_sync", fakeRoleSync{})
	mixed, _ = withAuditRecorder(mixed)

	w := httptest.NewRecorder()
	oidcRedirect(w, mixed)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "state cookie is missing")

	// Nothing reached the token endpoint for A's code.
	assert.Empty(t, env.server.verifiersFor(codeFromCallback(t, callbackA)))

	// Attempt B's own cookie still works: the failed A callback did not burn it.
	ok := env.completeCallback(callbackB, cookiesB)
	assert.Equal(t, http.StatusTemporaryRedirect, ok.Code, "body: %s", ok.Body.String())
}

// A verifier issued by provider A cannot be used against provider B: the
// provider is recorded inside the signed cookie and checked at the callback.
func TestOidcPkce_CrossProviderCallbackFails(t *testing.T) {
	envA := setupPkceIntegrationTest(t, "corp-a")

	// Add a second provider backed by its own fake server.
	serverB := newFakeOidcServer(t)
	util.Config.OidcProviders["corp-b"] = util.OidcProvider{
		ClientID:      "client-2",
		ClientSecret:  "secret-2",
		Scopes:        []string{"openid", "email", "profile"},
		AutoDiscovery: serverB.URL,
	}

	authURLA, cookiesA := envA.beginLogin()
	callbackA := envA.authorizeAtProvider(authURLA)

	// Replay A's callback against provider B's route, with A's cookie. The
	// cookie is signed for "corp-a", so the binding check rejects it.
	uA, _ := url.Parse(callbackA)
	forgedCallback := "/api/auth/oidc/corp-b/redirect?" + uA.RawQuery

	r := httptest.NewRequest(http.MethodGet, forgedCallback, nil)
	r = mux.SetURLVars(r, map[string]string{"provider": "corp-b"})
	for _, c := range cookiesA {
		r.AddCookie(c)
	}
	r, _ = withAuditRecorder(r)

	w := httptest.NewRecorder()
	oidcRedirect(w, r)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "state cookie is missing")

	// Provider B never received a token exchange.
	assert.Empty(t, serverB.allVerifiers)
}

// An expired verifier must be rejected even if the cookie is still present.
func TestOidcPkce_ExpiredVerifierFails(t *testing.T) {
	env := setupPkceIntegrationTest(t, "corp")

	authorizeURL, cookies := env.beginLogin()
	state := stateFromAuthorizeURL(t, authorizeURL)

	// Re-sign the same payload with an expiry in the past.
	var pkce oidcPkceData
	require.NoError(t, util.Cookie.Decode(pkceCookieName(state.ID), cookies[0].Value, &pkce))
	pkce.Expires = 1 // 1970-01-01
	expiredValue, err := util.Cookie.Encode(pkceCookieName(state.ID), &pkce)
	require.NoError(t, err)
	cookies[0].Value = expiredValue

	callbackURL := env.authorizeAtProvider(authorizeURL)

	r := env.callbackRequest(callbackURL, cookies)
	r = helpers.SetContextValue(r, "role_sync", fakeRoleSync{})
	r, _ = withAuditRecorder(r)

	w := httptest.NewRecorder()
	oidcRedirect(w, r)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "state cookie is missing")

	assert.Empty(t, env.server.verifiersFor(codeFromCallback(t, callbackURL)))
}

// Two sign-ins started in parallel keep independent verifiers: each completes
// with its own, and neither provider-side challenge matches the other verifier.
func TestOidcPkce_ParallelLoginsDoNotCross(t *testing.T) {
	env := setupPkceIntegrationTest(t, "corp")

	urlA, cookiesA := env.beginLogin()
	urlB, cookiesB := env.beginLogin()

	var pkceA, pkceB oidcPkceData
	require.NoError(t, util.Cookie.Decode(cookiesA[0].Name, cookiesA[0].Value, &pkceA))
	require.NoError(t, util.Cookie.Decode(cookiesB[0].Name, cookiesB[0].Value, &pkceB))
	assert.NotEqual(t, pkceA.Verifier, pkceB.Verifier)

	callbackA := env.authorizeAtProvider(urlA)
	callbackB := env.authorizeAtProvider(urlB)

	wA := env.completeCallback(callbackA, cookiesA)
	wB := env.completeCallback(callbackB, cookiesB)
	require.Equal(t, http.StatusTemporaryRedirect, wA.Code, "body: %s", wA.Body.String())
	require.Equal(t, http.StatusTemporaryRedirect, wB.Code, "body: %s", wB.Body.String())

	gotA := env.server.verifiersFor(codeFromCallback(t, callbackA))
	gotB := env.server.verifiersFor(codeFromCallback(t, callbackB))
	require.Len(t, gotA, 1)
	require.Len(t, gotB, 1)
	assert.Equal(t, pkceA.Verifier, gotA[0])
	assert.Equal(t, pkceB.Verifier, gotB[0])
	assert.NotEqual(t, gotA[0], gotB[0])

	// Each challenge is satisfied only by its own verifier.
	assert.Equal(t, oauth2.S256ChallengeFromVerifier(gotA[0]), env.server.challengeFor(codeFromCallback(t, callbackA)))
	assert.Equal(t, oauth2.S256ChallengeFromVerifier(gotB[0]), env.server.challengeFor(codeFromCallback(t, callbackB)))
}

// A tampered cookie (re-signed by nobody, raw value replaced) is rejected.
func TestOidcPkce_ForgedCookieFails(t *testing.T) {
	env := setupPkceIntegrationTest(t, "corp")

	authorizeURL, cookies := env.beginLogin()
	cookies[0].Value = "forged"

	r := env.callbackRequest(authorizeURL, cookies)
	r = helpers.SetContextValue(r, "role_sync", fakeRoleSync{})
	r, _ = withAuditRecorder(r)

	w := httptest.NewRecorder()
	oidcRedirect(w, r)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "state cookie is missing")
}

// Without any PKCE cookie at all the legacy "state cookie is missing" message
// and status are preserved.
func TestOidcPkce_MissingCookieFails(t *testing.T) {
	env := setupPkceIntegrationTest(t, "corp")

	authorizeURL, _ := env.beginLogin()
	callbackURL := env.authorizeAtProvider(authorizeURL)

	r := env.callbackRequest(callbackURL, nil)
	r = helpers.SetContextValue(r, "role_sync", fakeRoleSync{})
	r, _ = withAuditRecorder(r)

	w := httptest.NewRecorder()
	oidcRedirect(w, r)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "state cookie is missing")
}
