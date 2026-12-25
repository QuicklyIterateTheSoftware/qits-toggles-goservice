package config

import (
	"strings"
	"testing"
	"time"
)

func TestDefaults(t *testing.T) {
	t.Setenv("QITS_DOMAIN", "example.test")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	want := Config{
		Domain: "example.test", Addr: ":8080", TLSAddr: ":443", TLS: true, Gate: true, CORS: true,
		FreezeTTL: time.Hour, RetireAfter: 72 * time.Hour, RetireProject: "qits",
		MaintenanceURL: "https://maintenance.qits.example.test/maintenance",
		ProjectsURL:    "https://projects.qits.example.test/projects",
		DeploymentsURL: "https://deployments.qits.example.test/deployments",
	}
	if c != want {
		t.Fatalf("got %+v", c)
	}
}

func TestSettings(t *testing.T) {
	t.Setenv("QITS_DOMAIN", "example.test")
	t.Setenv("QITS_TOGGLES_RETIRE_AFTER", "24h")
	t.Setenv("QITS_INGRESS_AUTH_ENABLED", "false")
	t.Setenv("QITS_TOGGLES_PROJECTS_URL", "http://projects:8080/projects/")
	t.Setenv("QITS_TOGGLES_DEPLOYMENTS_URL", "http://deployments:8080/deployments/")
	c, err := Load()
	if err != nil || c.RetireAfter != 24*time.Hour || c.Gate || c.ProjectsURL != "http://projects:8080/projects" ||
		c.DeploymentsURL != "http://deployments:8080/deployments" {
		t.Fatalf("got %+v, %v", c, err)
	}
}

func TestRefusals(t *testing.T) {
	for key, value := range map[string]string{
		"QITS_DOMAIN":               "",
		"QITS_INGRESS_TLS_ENABLED":  "perhaps",
		"QITS_TOGGLES_FREEZE_TTL":   "0s",
		"QITS_TOGGLES_RETIRE_AFTER": "3 days",
	} {
		t.Run(key, func(t *testing.T) {
			t.Setenv("QITS_DOMAIN", "example.test")
			t.Setenv(key, value)
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), key) {
				t.Fatalf("got %v", err)
			}
		})
	}
}
