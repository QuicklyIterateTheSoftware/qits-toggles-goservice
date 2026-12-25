// Package config reads the service's settings from the environment.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config is everything a deployment can set.
type Config struct {
	Domain         string        // QITS_DOMAIN
	Addr           string        // QITS_HTTP_ADDR
	TLSAddr        string        // QITS_TLS_ADDR
	TLS            bool          // QITS_INGRESS_TLS_ENABLED
	Gate           bool          // QITS_INGRESS_AUTH_ENABLED
	CORS           bool          // QITS_INGRESS_CORS_ENABLED
	FreezeTTL      time.Duration // QITS_TOGGLES_FREEZE_TTL: how long a chain keeps its answer
	RetireAfter    time.Duration // QITS_TOGGLES_RETIRE_AFTER: how long a toggle must be unused
	RetireProject  string        // QITS_TOGGLES_RETIRE_PROJECT: where the removal tickets go
	MaintenanceURL string        // QITS_TOGGLES_MAINTENANCE_URL
	ProjectsURL    string        // QITS_TOGGLES_PROJECTS_URL
	DeploymentsURL string        // QITS_TOGGLES_DEPLOYMENTS_URL
}

// Load reads the environment. QITS_DOMAIN has no default.
func Load() (Config, error) {
	domain := text("QITS_DOMAIN", "")
	if domain == "" {
		return Config{}, fmt.Errorf("QITS_DOMAIN is not set")
	}
	c := Config{
		Domain:         domain,
		Addr:           text("QITS_HTTP_ADDR", ":8080"),
		TLSAddr:        text("QITS_TLS_ADDR", ":443"),
		RetireProject:  text("QITS_TOGGLES_RETIRE_PROJECT", "qits"),
		MaintenanceURL: strings.TrimRight(text("QITS_TOGGLES_MAINTENANCE_URL", "https://maintenance.qits."+domain+"/maintenance"), "/"),
		ProjectsURL:    strings.TrimRight(text("QITS_TOGGLES_PROJECTS_URL", "https://projects.qits."+domain+"/projects"), "/"),
		DeploymentsURL: strings.TrimRight(text("QITS_TOGGLES_DEPLOYMENTS_URL", "https://deployments.qits."+domain+"/deployments"), "/"),
	}
	for key, into := range map[string]*bool{
		"QITS_INGRESS_TLS_ENABLED": &c.TLS, "QITS_INGRESS_AUTH_ENABLED": &c.Gate, "QITS_INGRESS_CORS_ENABLED": &c.CORS,
	} {
		v, err := strconv.ParseBool(text(key, "true"))
		if err != nil {
			return Config{}, fmt.Errorf("%s: %w", key, err)
		}
		*into = v
	}
	for key, d := range map[string]struct {
		into *time.Duration
		def  string
	}{
		"QITS_TOGGLES_FREEZE_TTL":   {&c.FreezeTTL, "1h"},
		"QITS_TOGGLES_RETIRE_AFTER": {&c.RetireAfter, "72h"},
	} {
		v, err := time.ParseDuration(text(key, d.def))
		if err != nil || v <= 0 {
			return Config{}, fmt.Errorf("%s: want a positive duration such as %s", key, d.def)
		}
		*d.into = v
	}
	return c, nil
}

func text(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}
