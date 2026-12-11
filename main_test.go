package main

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func node(t *testing.T) (*Engine, string) {
	t.Helper()
	root := t.TempDir()
	root, _ = filepath.EvalSymlinks(root)
	data := filepath.Join(root, "config")
	if err := os.Mkdir(data, 0700); err != nil {
		t.Fatal(err)
	}
	e, err := loadEngine(filepath.Join(root, "state"))
	if err != nil {
		t.Fatal(err)
	}
	e.cfg.Listen = "127.0.0.1:0"
	e.cfg.Scopes = map[string]Scope{"proxy": {Root: data, Extensions: []string{".json"}}}
	if err = e.validateConfig(); err != nil {
		t.Fatal(err)
	}
	return e, data
}
func put(t *testing.T, root, name, value string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), []byte(value), 0600); err != nil {
		t.Fatal(err)
	}
}
func get(t *testing.T, root, name string) string {
	t.Helper()
	b, e := os.ReadFile(filepath.Join(root, name))
	if e != nil {
		t.Fatal(e)
	}
	return string(b)
}
func scan(t *testing.T, e *Engine) {
	t.Helper()
	if err := e.scan(); err != nil {
		t.Fatal(err)
	}
}
func syncFrom(t *testing.T, dst, src *Engine) {
	t.Helper()
	if err := dst.ingest(src.state.Records); err != nil {
		t.Fatal(err)
	}
}
func TestReplicationAndPartition(t *testing.T) {
	a, ar := node(t)
	b, br := node(t)
	c, cr := node(t)
	put(t, ar, "app.json", `{"target":"original"}`)
	scan(t, a)
	syncFrom(t, b, a)
	syncFrom(t, c, b)
	if get(t, cr, "app.json") != `{"target":"original"}` {
		t.Fatal("transitive replication")
	}
	// independent edits while disconnected
	put(t, ar, "one.json", `{"node":1}`)
	put(t, br, "two.json", `{"node":2}`)
	scan(t, a)
	scan(t, b)
	syncFrom(t, a, b)
	syncFrom(t, b, a)
	syncFrom(t, c, b)
	if get(t, cr, "one.json") != `{"node":1}` || get(t, cr, "two.json") != `{"node":2}` {
		t.Fatal("independent edits lost")
	}
	// same file, concurrent edits
	put(t, ar, "app.json", `{"target":"a"}`)
	put(t, br, "app.json", `{"target":"b"}`)
	scan(t, a)
	scan(t, b)
	syncFrom(t, a, b)
	syncFrom(t, b, a)
	if len(a.state.Records["proxy/app.json"]) != 2 || get(t, ar, "app.json") != `{"target":"a"}` || get(t, br, "app.json") != `{"target":"b"}` {
		t.Fatal("conflict overwritten")
	}
	// explicit resolution merges observed clocks
	key := "proxy/app.json"
	clock := map[string]uint64{}
	for _, v := range a.state.Records[key] {
		for k, n := range v.Clock {
			if n > clock[k] {
				clock[k] = n
			}
		}
	}
	clock[a.id]++
	v := Version{Clock: clock, Data: []byte(`{"target":"resolved"}`)}
	v.Hash = digest(v.Data)
	a.state.Records[key] = []Version{v}
	if err := a.apply(); err != nil {
		t.Fatal(err)
	}
	syncFrom(t, b, a)
	syncFrom(t, c, b)
	if get(t, cr, "app.json") != string(v.Data) {
		t.Fatal("resolution not propagated")
	}
	if err := os.Remove(filepath.Join(ar, "app.json")); err != nil {
		t.Fatal(err)
	}
	scan(t, a)
	syncFrom(t, b, a)
	syncFrom(t, c, b)
	if _, err := os.Stat(filepath.Join(cr, "app.json")); !os.IsNotExist(err) {
		t.Fatal("delete not replicated")
	}
}
func TestMutualTLS(t *testing.T) {
	a, ar := node(t)
	b, br := node(t)
	c, _ := node(t)
	put(t, ar, "app.json", `{"ok":true}`)
	scan(t, a)
	l, s, err := a.servePeer()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	go s.Serve(l)
	p := Peer{Address: "https://" + l.Addr().String(), Fingerprint: a.id}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	a.mu.Lock()
	a.cfg.Peers = []Peer{{Address: "https://127.0.0.1:12345", Fingerprint: b.id}}
	a.mu.Unlock()
	if _, err = c.pull(ctx, p); err == nil {
		t.Fatal("untrusted client accepted")
	}
	wrong := p
	wrong.Fingerprint = c.id
	if _, err = b.pull(ctx, wrong); err == nil {
		t.Fatal("incorrect server pin accepted")
	}
	records, err := b.pull(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if err = b.ingest(records); err != nil {
		t.Fatal(err)
	}
	if get(t, br, "app.json") != `{"ok":true}` {
		t.Fatal("network replication failed")
	}
	// No TLS client certificate is also rejected.
	if _, err = http.Get(p.Address + "/v1/state"); err == nil {
		t.Fatal("plain client accepted")
	}
}
func TestPathAndMalformedInput(t *testing.T) {
	a, ar := node(t)
	for _, k := range []string{"proxy/../x.json", "proxy/.secret.json", "other/file.json", "proxy/a.db", "proxy/a.sh"} {
		if _, err := a.target(k); err == nil {
			t.Fatalf("accepted %s", k)
		}
	}
	put(t, ar, "broken.json", "{")
	if err := a.scan(); err == nil {
		t.Fatal("invalid JSON accepted")
	}
}