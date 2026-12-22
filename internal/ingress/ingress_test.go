package ingress

// The callers through the gate, each in the credential
// form its code sends. The service behind the gate is a stand-in that says who reached it.

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"qits.wohlben.eu/qits-integrations-golib/auth"
	"qits.wohlben.eu/qits-toggles-goservice/internal/testkit"
)

const (
	domain      = "example.test"
	landing     = "https://qits." + domain
	togglesPath = "/toggles/api/toggles"
)

// gated wraps a stand-in service in the full direct-ingress stack against a fake idp.
func gated(t *testing.T) (http.Handler, *testkit.Idp) {
	t.Helper()
	idp := testkit.NewIdp(t)
	t.Setenv("QITS_DOMAIN", domain)
	t.Setenv("QITS_RESOURCE_IDP_URL", idp.URL)
	t.Setenv("QITS_RESOURCE_IDP_CLIENT_ID", "qits-toggles")
	t.Setenv("QITS_RESOURCE_IDP_CLIENT_SECRET", "secret")
	tokens, err := auth.FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	validator := &auth.Validator{IdpURL: idp.URL}
	service := validator.Middleware("qits:admin")(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	mux := http.NewServeMux()
	mux.Handle("/toggles/api/", service)
	mux.HandleFunc("/toggles/q/", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	session := &auth.SessionGate{Client: tokens} // no paths: Wrap names the session paths
	h := Wrap(mux, Options{
		CORS:    true,
		Domain:  domain,
		Gate:    &auth.Normalizer{Validator: validator, Client: tokens},
		Session: session,
	})
	if !slices.Equal(session.Paths, SessionPaths) {
		t.Fatalf("the session gate guards %v, want %v", session.Paths, SessionPaths)
	}
	return h, idp
}

func serve(h http.Handler, method, path string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestTheLandingPageReadsTheTogglesWithAPersonsToken(t *testing.T) {
	h, idp := gated(t)
	preflight := serve(h, http.MethodOptions, togglesPath, map[string]string{
		"Origin":                         landing,
		"Access-Control-Request-Method":  "GET",
		"Access-Control-Request-Headers": "authorization",
	})
	if preflight.Code != http.StatusNoContent || preflight.Header().Get("Access-Control-Allow-Origin") != landing {
		t.Fatalf("preflight = %d %v", preflight.Code, preflight.Header())
	}
	read := serve(h, http.MethodGet, togglesPath, map[string]string{
		"Origin":        landing,
		"Authorization": "Bearer " + idp.Mint(t, "a-person", "qits:admin"),
	})
	if read.Code != http.StatusOK || read.Header().Get("Access-Control-Allow-Origin") != landing ||
		read.Header().Get("Access-Control-Allow-Credentials") != "true" {
		t.Fatalf("read = %d %v", read.Code, read.Header())
	}
}

func TestOnlyHealthIsAnonymous(t *testing.T) {
	h, _ := gated(t)
	for _, tc := range []struct {
		path string
		want int
	}{
		{"/toggles/q/health/ready", http.StatusOK},
		{"/toggles/q/health/live", http.StatusOK},
		{togglesPath, http.StatusUnauthorized},
		{"/toggles/q/openapi", http.StatusUnauthorized},
	} {
		if rec := serve(h, http.MethodGet, tc.path, nil); rec.Code != tc.want {
			t.Errorf("GET %s = %d, want %d", tc.path, rec.Code, tc.want)
		}
	}
}

func TestASignedInBrowserIsStillRefusedTheApiWithItsCookieAlone(t *testing.T) {
	h, _ := gated(t)
	rec := serve(h, http.MethodGet, togglesPath, map[string]string{"Cookie": "qits-session=session-0001"})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("a cookie on the API = %d, want 401", rec.Code)
	}
}

func TestWithNoOptionsNothingIsInFront(t *testing.T) {
	h := Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }), Options{})
	if rec := serve(h, http.MethodGet, togglesPath, nil); rec.Code != http.StatusTeapot {
		t.Fatalf("got %d", rec.Code)
	}
}
