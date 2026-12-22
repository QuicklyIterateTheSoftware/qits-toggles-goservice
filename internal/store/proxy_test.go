package store_test

import (
	"io"
	"net"
	"strconv"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"qits.wohlben.eu/qits-integrations-golib/db"
	"qits.wohlben.eu/qits-toggles-goservice/migrations"
)

func migrate(t *testing.T, pool *db.Pool) {
	t.Helper()
	if _, err := db.Migrate(ctx, pool, migrations.FS, db.MigrateOptions{}); err != nil {
		t.Fatal(err)
	}
}

// proxy stands between a pool and Postgres, so that a test can take Postgres away.
type proxy struct {
	t      *testing.T
	addr   string
	target string
	mu     sync.Mutex
	ln     net.Listener
	conns  []net.Conn
}

// newProxy points cfg at a proxy to where it pointed.
func newProxy(t *testing.T, cfg *pgxpool.Config) *proxy {
	c := cfg.ConnConfig
	p := &proxy{t: t, addr: "127.0.0.1:0", target: net.JoinHostPort(c.Host, strconv.Itoa(int(c.Port)))}
	p.back()
	t.Cleanup(p.away)
	c.Host, c.Port, c.Fallbacks = "127.0.0.1", uint16(p.ln.Addr().(*net.TCPAddr).Port), nil
	return p
}

// away closes every connection and refuses new ones.
func (p *proxy) away() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ln.Close()
	for _, c := range p.conns {
		c.Close()
	}
	p.conns = nil
}

func (p *proxy) back() {
	ln, err := net.Listen("tcp", p.addr)
	if err != nil {
		p.t.Error(err)
		return
	}
	p.mu.Lock()
	p.ln, p.addr = ln, ln.Addr().String()
	p.mu.Unlock()
	go func() {
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", p.target)
			if err != nil {
				in.Close()
				continue
			}
			p.mu.Lock()
			p.conns = append(p.conns, in, out)
			p.mu.Unlock()
			go func() { _, _ = io.Copy(out, in); out.Close() }()
			go func() { _, _ = io.Copy(in, out); in.Close() }()
		}
	}()
}
