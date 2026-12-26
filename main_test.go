package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"qits.wohlben.eu/qits-integrations-golib/auth"
	"qits.wohlben.eu/qits-integrations-golib/pgtest"
	"qits.wohlben.eu/qits-integrations-golib/tlscert"
	"qits.wohlben.eu/qits-toggles-goservice/internal/config"
	"qits.wohlben.eu/qits-toggles-goservice/internal/testkit"
)

func TestMain(m *testing.M) { testkit.Main(m) }

const servedHost = "toggles.qits.example.test"

func writeSelfSignedCert(t *testing.T) (certPath, keyPath string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "test.local"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	dir := t.TempDir()
	certPath = filepath.Join(dir, "cert.pem")
	keyPath = filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatalf("write cert: %v", err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	return certPath, keyPath
}

// tempDB makes a database for one test and runs setup in it.
func tempDB(t *testing.T, setup ...string) string {
	t.Helper()
	return pgtest.Database(t, func(ctx context.Context, dsn string) error {
		if len(setup) == 0 {
			return nil
		}
		conn, err := pgx.Connect(ctx, dsn)
		if err != nil {
			return err
		}
		defer conn.Close(ctx)
		for _, stmt := range setup {
			if _, err := conn.Exec(ctx, stmt); err != nil {
				return fmt.Errorf("%s: %w", stmt, err)
			}
		}
		return nil
	})
}

// missingDB names a database that does not exist on the test server: the
// process's own database name, which no other process shares, with a suffix.
func missingDB(t *testing.T) string {
	t.Helper()
	u, err := url.Parse(pgtest.DSN(t))
	if err != nil {
		t.Fatal(err)
	}
	u.Path += "_missing"
	return u.String()
}

// serviceEnv is the environment a deployment hands the service, with no certificate.
func serviceEnv(t *testing.T, dsn, idpURL string) {
	t.Helper()
	for k, v := range map[string]string{
		"QITS_DOMAIN":                     "example.test",
		"QITS_HTTP_ADDR":                  "127.0.0.1:0",
		"QITS_TLS_ADDR":                   "127.0.0.1:0",
		"QITS_CERTIFICATES_CLIENT_URL":    "https://127.0.0.1:1/a1",
		"QITS_RESOURCE_DB_URL":            dsn,
		"QITS_RESOURCE_EVENTSTREAM_URL":   tempDB(t),
		"QITS_EVENTSTREAM_ENABLED":        "true",
		"QITS_EVENTS_URL":                 "http://127.0.0.1:1",
		"QITS_RESOURCE_IDP_CLIENT_ID":     "test-client",
		"QITS_RESOURCE_IDP_CLIENT_SECRET": "test-secret",
		"QITS_RESOURCE_IDP_URL":           idpURL,
		"OTEL_EXPORTER_OTLP_ENDPOINT":     "",
		tlscert.EnvCertFile:               "",
		tlscert.EnvKeyFile:                "",
	} {
		t.Setenv(k, v)
	}
}

func TestTheServiceDoesNotStart(t *testing.T) {
	cert, key := writeSelfSignedCert(t)
	good := tempDB(t)
	for _, tc := range []struct {
		name string
		dsn  func(t *testing.T) string
		env  map[string]string
		want string
	}{
		{name: "configuration", env: map[string]string{"QITS_TOGGLES_FREEZE_TTL": "bogus"}, want: "QITS_TOGGLES_FREEZE_TTL"},
		{name: "idp client", env: map[string]string{"QITS_RESOURCE_IDP_CLIENT_ID": ""}, want: "no idp client configured"},
		{name: "half a certificate pair", env: map[string]string{tlscert.EnvCertFile: cert}, want: "half a certificate pair"},
		{name: "database", dsn: missingDB, want: "open the database"},
		{name: "migrations", dsn: func(t *testing.T) string { return tempDB(t, "CREATE TABLE schema_migrations (unexpected int)") }, want: "migrate the database"},
		{name: "no eventstream database", env: map[string]string{"QITS_RESOURCE_EVENTSTREAM_URL": ""}, want: "QITS_RESOURCE_EVENTSTREAM_URL is not set"},
		{name: "eventstream database", env: map[string]string{"QITS_RESOURCE_EVENTSTREAM_URL": missingDB(t)}, want: "open the eventstream database"},
		{name: "eventstream migrations", env: map[string]string{"QITS_RESOURCE_EVENTSTREAM_URL": tempDB(t, "CREATE TABLE schema_migrations (unexpected int)")}, want: "migrate the eventstream database"},
		{name: "address of qits-events", env: map[string]string{"QITS_EVENTS_URL": "ftp://events.example.test"}, want: "not http or https"},
		{name: "reconcile", dsn: func(t *testing.T) string {
			dsn := tempDB(t)
			serviceEnv(t, dsn, "http://127.0.0.1:1/idp")
			stopped, stop := context.WithCancel(context.Background())
			if err := runService(stopped, func(net.Addr, net.Addr) { stop() }); err != nil {
				t.Fatal(err)
			}
			conn, err := pgx.Connect(context.Background(), dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(context.Background())
			if _, err := conn.Exec(context.Background(), "DROP TABLE toggle CASCADE"); err != nil {
				t.Fatal(err)
			}
			return dsn
		}, want: "reconcile the declared toggles"},
		{name: "listener", env: map[string]string{"QITS_HTTP_ADDR": "127.0.0.1:99999"}, want: "invalid port"},
		{name: "tls listener", env: map[string]string{tlscert.EnvCertFile: cert, tlscert.EnvKeyFile: key, "QITS_TLS_ADDR": "127.0.0.1:99999"}, want: "invalid port"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dsn := good
			if tc.dsn != nil {
				dsn = tc.dsn(t)
			}
			serviceEnv(t, dsn, "http://127.0.0.1:1/idp")
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			err := runService(ctx, func(net.Addr, net.Addr) { t.Error("it listens") })
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func TestStartAnswersOneOnAFailedStart(t *testing.T) {
	serviceEnv(t, "postgres://unused", "http://127.0.0.1:1/idp")
	t.Setenv("QITS_TOGGLES_FREEZE_TTL", "bogus")
	if code := start(); code != 1 {
		t.Fatalf("start() = %d, want 1", code)
	}
}

func TestStartAnswersZeroWhenSIGTERMStopsIt(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	serviceEnv(t, tempDB(t), "http://127.0.0.1:1/idp")
	t.Setenv("QITS_HTTP_ADDR", addr)

	done := make(chan int, 1)
	go func() { done <- start() }()
	deadline := time.Now().Add(20 * time.Second)
	for {
		resp, err := http.Get("http://" + addr + "/toggles/q/health/live")
		if err == nil {
			resp.Body.Close()
			break
		}
		select {
		case code := <-done:
			t.Fatalf("start() returned %d before it listened", code)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("start() never listened")
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = syscall.Kill(os.Getpid(), syscall.SIGHUP) // ignored
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("start() = %d, want 0", code)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("SIGTERM did not stop start()")
	}
}

// call sends one request and returns its status and body.
func call(t *testing.T, client *http.Client, method, url, token string, headers map[string]string, body string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		if k == "Host" {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(resp.Body)
	return resp.StatusCode, buf.Bytes()
}

// The whole service, with its certificate and the gate on.
func TestTheServiceAsItIsDeployed(t *testing.T) {
	idp := testkit.NewIdp(t)
	serviceEnv(t, tempDB(t), idp.URL)
	cert, key := writeSelfSignedCert(t)
	t.Setenv(tlscert.EnvCertFile, cert)
	t.Setenv(tlscert.EnvKeyFile, key)
	t.Setenv(tlscert.EnvServedHosts, servedHost)
	maintenance := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"pacts":[]}`))
	}))
	defer maintenance.Close()
	t.Setenv("QITS_TOGGLES_MAINTENANCE_URL", maintenance.URL+"/maintenance")
	t.Setenv("QITS_TOGGLES_DEPLOYMENTS_URL", "http://127.0.0.1:1/deployments")
	events := testkit.NewEvents(t)
	t.Setenv("QITS_EVENTS_URL", events.URL)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan [2]net.Addr, 1)
	ended := make(chan error, 1)
	go func() {
		ended <- runService(ctx, func(plain, secure net.Addr) { ready <- [2]net.Addr{plain, secure} })
	}()
	var addrs [2]net.Addr
	select {
	case addrs = <-ready:
	case err := <-ended:
		t.Fatalf("it ended: %v", err)
	case <-time.After(20 * time.Second):
		t.Fatal("it does not listen")
	}
	if addrs[1] == nil {
		t.Fatal("no TLS with a certificate")
	}
	plain, secure := "http://"+addrs[0].String(), "https://"+addrs[1].String()
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true, ServerName: servedHost}, //nolint:gosec // self-signed test certificate
	}}
	person, service := idp.Mint(t, "a-person", "qits:user"), idp.Mint(t, "dev-qits-consumer", "qits:system")
	admin := idp.Mint(t, "an-admin", "qits:admin")
	host := map[string]string{"Host": servedHost}
	for _, tc := range []struct {
		name, method, url, token string
		headers                  map[string]string
		want                     int
		body                     string
	}{
		{"readiness, anonymously", "GET", plain + "/toggles/q/health/ready", "", nil, 200, `"UP"`},
		{"the list, anonymously", "GET", plain + "/toggles/api/toggles", "", nil, 401, ""},
		{"a path nothing serves, anonymously", "GET", plain + "/toggles/api/nothing", "", nil, 401, ""},
		{"the document, anonymously", "GET", plain + "/toggles/q/openapi", "", nil, 401, ""},
		{"the list for a person", "GET", plain + "/toggles/api/toggles", person, nil, 200, `"slug":"toggles-smoke"`},
		{"a value over TLS", "GET", secure + "/toggles/api/toggle/toggles-smoke/boolean", service, host, 200, "false"},
		{"another name over TLS", "GET", secure + "/toggles/q/health/ready", "", map[string]string{"Host": "other.qits.example.test"}, 421, ""},
		{"a run with qits-deployments away", "POST", plain + "/toggles/api/retirement/runs", service, nil, 502, "qits-deployments did not answer"},
	} {
		if code, body := call(t, client, tc.method, tc.url, tc.token, tc.headers, ""); code != tc.want || !strings.Contains(string(body), tc.body) {
			t.Errorf("%s = %d %s, want %d with %s", tc.name, code, body, tc.want, tc.body)
		}
	}
	newRules := `{"version":0,"rules":[{"kind":"STATIC","value":true}]}`
	if code, body := call(t, client, "PUT", plain+"/toggles/api/toggles/toggles-smoke/rules", admin, nil, newRules); code != 200 {
		t.Errorf("new rules = %d %s", code, body)
	}
	cancel()
	select {
	case err := <-ended:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("it does not stop")
	}
	// Nothing is left behind: the stop publishes what the loop did not come to.
	var changes []string
	for _, e := range events.Take() {
		var payload struct{ Slug, Change string }
		if err := json.Unmarshal([]byte(e.Payload), &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Slug == "toggles-smoke" { // the others are created too
			changes = append(changes, e.Name+" "+payload.Slug+" "+payload.Change)
		}
	}
	if want := []string{"ToggleChanged toggles-smoke CREATED", "ToggleChanged toggles-smoke RULES"}; !slices.Equal(changes, want) {
		t.Errorf("published %v, want %v", changes, want)
	}
}

func TestWhatStandsInFront(t *testing.T) {
	cfg := config.Config{Domain: "example.test", TLS: true, Gate: true, CORS: true}
	cert, key := writeSelfSignedCert(t)
	t.Setenv(tlscert.EnvCertFile, cert)
	t.Setenv(tlscert.EnvKeyFile, key)
	front := func(cfg config.Config) (cors, gate, session bool) {
		t.Helper()
		holder, err := certificateFromEnv(cfg, &auth.ClientCredentials{})
		if err != nil {
			t.Fatal(err)
		}
		o := ingressOptions(cfg, holder, auth.NewValidator(), nil, slog.Default())
		return o.CORS, o.Gate != nil, o.Session != nil
	}
	if cors, gate, session := front(cfg); !cors || !gate || !session {
		t.Error("with a certificate something is missing")
	}
	cfg.Gate = false
	if cors, gate, session := front(cfg); !cors || gate || session {
		t.Error("the gate is off, and something of it is there")
	}
	cfg.TLS = false
	if cors, gate, session := front(cfg); cors || gate || session {
		t.Error("TLS is off, and something is in front")
	}
}
