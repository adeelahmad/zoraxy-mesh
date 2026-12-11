package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

const maxFile = 2 << 20
const maxState = 48 << 20
const maxRecords = 10000
const pluginID = "net.zoraxy.mesh"

type Peer struct {
	Address     string `json:"address"`
	Fingerprint string `json:"fingerprint"`
}
type Scope struct {
	Root       string   `json:"root"`
	Extensions []string `json:"extensions"`
	Exclude    []string `json:"exclude,omitempty"`
	ValidateJSON bool `json:"validate_json,omitempty"`
	Files []string `json:"files,omitempty"`
	PeerFingerprints []string `json:"peer_fingerprints,omitempty"`
}
type Config struct {
	Listen   string           `json:"listen"`
	Interval int              `json:"interval_seconds"`
	Scopes   map[string]Scope `json:"scopes"`
	Peers    []Peer           `json:"peers"`
	Paused   bool             `json:"paused"`
	Activation *Activation `json:"activation,omitempty"`
}
type Version struct {
	Clock   map[string]uint64 `json:"clock"`
	Data    []byte            `json:"data,omitempty"`
	Deleted bool              `json:"deleted"`
	Hash    string            `json:"hash"`
}
type State struct {
	Records  map[string][]Version `json:"records"`
	Baseline map[string]string    `json:"baseline"`
	Pending  map[string]string    `json:"pending"`
	Restart  bool                 `json:"restart_required"`
}
type Engine struct {
 activeListen string
	mu            sync.Mutex
	cfg           Config
	state         State
	dir, id, csrf string
	cert          tls.Certificate
	statuses      map[string]string
	lastError     string
	trigger       chan struct{}
	drained bool
	monitorInitialized bool
}

func digest(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func randomID() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}
func validID(s string) bool {
	b, e := hex.DecodeString(s)
	return e == nil && len(b) == 32 && s == strings.ToLower(s)
}
func atomicWrite(name string, b []byte, mode os.FileMode) error {
	f, e := os.CreateTemp(filepath.Dir(name), ".mesh-tmp-")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if e = f.Chmod(mode); e == nil {
		_, e = f.Write(b)
	}
	if e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e == nil {
		e = ce
	}
	if e != nil {
		return e
	}
	if e = os.Rename(f.Name(), name); e != nil {
		return e
	}
	d, e := os.Open(filepath.Dir(name))
	if e == nil {
		defer d.Close()
		_ = d.Sync()
	}
	return nil
}
func writeJSON(name string, v any) error {
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	if len(b) > maxState {
		return errors.New("state size limit exceeded")
	}
	return atomicWrite(name, b, 0600)
}
func readJSON(name string, v any) error {
	f, e := os.Open(name)
	if e != nil {
		return e
	}
	defer f.Close()
	return decode(f, v)
}
func decode(r io.Reader, v any) error {
	b, e := io.ReadAll(io.LimitReader(r, maxState+1))
	if e != nil {
		return e
	}
	if len(b) > maxState {
		return errors.New("payload too large")
	}
	return json.Unmarshal(b, v)
}
func identity(dir string) (tls.Certificate, string, error) {
	file := filepath.Join(dir, "identity.pem")
	b, e := os.ReadFile(file)
	if errors.Is(e, os.ErrNotExist) {
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return tls.Certificate{}, "", err
		}
		serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
		if err != nil {
			return tls.Certificate{}, "", err
		}
		now := time.Now()
		t := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "Zoraxy Mesh"}, NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(10, 0, 0), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}}
		der, err := x509.CreateCertificate(rand.Reader, t, t, pub, priv)
		if err != nil {
			return tls.Certificate{}, "", err
		}
		key, err := x509.MarshalPKCS8PrivateKey(priv)
		if err != nil {
			return tls.Certificate{}, "", err
		}
		b = append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})...)
		e = atomicWrite(file, b, 0600)
	}
	if e != nil {
		return tls.Certificate{}, "", e
	}
	c, e := tls.X509KeyPair(b, b)
	if e != nil {
		return c, "", e
	}
	return c, digest(c.Certificate[0]), nil
}
func validatePeer(p Peer) error {
	u, e := url.Parse(p.Address)
	if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.Port() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") || !validID(p.Fingerprint) {
		return errors.New("peer must be https://host:port with a 64-character lowercase SHA256 fingerprint")
	}
	return nil
}
func within(a, b string) bool {
	r, e := filepath.Rel(a, b)
	return e == nil && r != ".." && !strings.HasPrefix(r, ".."+string(os.PathSeparator))
}
func validScopeName(s string) bool {
	if s == "" || len(s) > 80 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}
func (e *Engine) validateConfig() error {
	if err := e.cfg.Activation.validate(); err != nil { return err }
	if e.cfg.Interval < 2 || e.cfg.Interval > 3600 {
		return errors.New("interval must be 2..3600 seconds")
	}
	if _, _, err := net.SplitHostPort(e.cfg.Listen); err != nil {
		return err
	}
	roots := []string{}
	for n, s := range e.cfg.Scopes {
		if !validScopeName(n) || !filepath.IsAbs(s.Root) || len(s.Extensions) == 0 {
			return fmt.Errorf("invalid scope %s: absolute root and explicit extensions required", n)
		}
		r := filepath.Clean(s.Root)
		real, err := filepath.EvalSymlinks(r)
		if err != nil || real != r {
			return fmt.Errorf("scope %s must exist and not use symlinks", n)
		}
		info, err := os.Stat(r)
		if err != nil || !info.IsDir() {
			return fmt.Errorf("scope %s is not directory", n)
		}
		if within(r, e.dir) || within(e.dir, r) {
			return fmt.Errorf("scope %s overlaps mesh state", n)
		}
		for _, other := range roots {
			if within(other, r) || within(r, other) {
				return errors.New("overlapping scopes")
			}
		}
		roots = append(roots, r)
		for _, x := range s.Extensions {
			if !allowedExtension(x) {
				return fmt.Errorf("unsupported extension %s", x)
			}
		}
		for _, x := range s.Exclude {
			if !validRelative(x) {
				return fmt.Errorf("invalid exclusion %s", x)
			}
		}
		for _, x := range s.Files {
			if !validRelative(x) { return fmt.Errorf("invalid selected file %s", x) }
		}
		for _, id := range s.PeerFingerprints {
			if !validID(id) { return fmt.Errorf("invalid scope peer fingerprint") }
		}
		s.Root = r
		e.cfg.Scopes[n] = s
	}
	seen := map[string]bool{}
	for _, p := range e.cfg.Peers {
		if err := validatePeer(p); err != nil {
			return err
		}
		if p.Fingerprint == e.id || seen[p.Fingerprint] {
			return errors.New("self or duplicate peer")
		}
		seen[p.Fingerprint] = true
	}
	return nil
}
func allowedExtension(x string) bool {
	switch x {
	case ".json", ".config", ".conf", ".yaml", ".yml", ".toml", ".ini", ".crt", ".pem", ".key", ".cer":
		return true
	}
	return false
}
func validRelative(s string) bool {
	if len(s) > 512 || s == "" || strings.ContainsAny(s, "\\:\x00") || path.Clean(s) != s || strings.HasPrefix(s, "/") {
		return false
	}
	for _, x := range strings.Split(s, "/") {
		if x == "" || strings.HasPrefix(x, ".") {
			return false
		}
	}
	return true
}
func (e *Engine) requiresJSON(key string) bool {
	name, _, _ := strings.Cut(key, "/")
	return e.cfg.Scopes[name].ValidateJSON || strings.HasSuffix(strings.ToLower(key), ".json")
}
func (e *Engine) target(key string) (string, error) {
	name, rel, ok := strings.Cut(key, "/")
	s, exists := e.cfg.Scopes[name]
	if !ok || !exists || !validRelative(rel) {
		return "", errors.New("path outside configured scope")
	}
	if len(s.Files) != 0 {
		found := false
		for _, x := range s.Files { if rel == x { found = true; break } }
		if !found { return "", errors.New("file not selected") }
	}
	for _, x := range s.Exclude {
		if rel == x || strings.HasPrefix(rel, x+"/") {
			return "", errors.New("excluded path")
		}
	}
	ext := strings.ToLower(path.Ext(rel))
	allowed := false
	for _, x := range s.Extensions {
		if ext == x {
			allowed = true
		}
	}
	if !allowed {
		return "", errors.New("extension excluded")
	}
	return filepath.Join(s.Root, filepath.FromSlash(rel)), nil
}

// Local administrators and the Zoraxy process must be trusted. Refuse symlinks and special files.
func safePath(p string, create bool) error {
	parent := filepath.Dir(p)
	if parent == p {
		return errors.New("invalid root")
	}
	parts := strings.Split(strings.TrimPrefix(parent, string(os.PathSeparator)), string(os.PathSeparator))
	cur := string(os.PathSeparator)
	for _, part := range parts {
		if part == "" {
			continue
		}
		cur = filepath.Join(cur, part)
		i, err := os.Lstat(cur)
		if errors.Is(err, os.ErrNotExist) && create {
			if err = os.Mkdir(cur, 0700); err != nil && !errors.Is(err, os.ErrExist) {
				return err
			}
			i, err = os.Lstat(cur)
		}
		if err != nil {
			return err
		}
		if !i.IsDir() || i.Mode()&os.ModeSymlink != 0 {
			return errors.New("unsafe directory")
		}
	}
	i, err := os.Lstat(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !i.Mode().IsRegular() {
		return errors.New("unsafe file")
	}
	return nil
}
func readFile(p string) ([]byte, error) {
	if err := safePath(p, false); err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err == nil && len(b) > maxFile {
		return nil, errors.New("file too large")
	}
	return b, err
}
func contentHash(b []byte, deleted bool) string {
	if deleted {
		return "deleted"
	}
	return digest(b)
}
func dominates(a, b map[string]uint64) bool {
	strict := false
	for k, v := range b {
		if a[k] < v {
			return false
		}
	}
	for k, v := range a {
		if v > b[k] {
			strict = true
		}
	}
	return strict
}
func equalClock(a, b map[string]uint64) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
func versionID(v Version) string { b, _ := json.Marshal(v); return digest(b) }
func merge(a []Version, b Version) []Version {
	for _, v := range a {
		if dominates(v.Clock, b.Clock) || versionID(v) == versionID(b) {
			return a
		}
	}
	out := make([]Version, 0, len(a)+1)
	for _, v := range a {
		if !dominates(b.Clock, v.Clock) {
			out = append(out, v)
		}
	}
	out = append(out, b)
	sort.Slice(out, func(i, j int) bool { return versionID(out[i]) < versionID(out[j]) })
	return out
}
func validVersion(v Version) bool {
	if len(v.Clock) == 0 || len(v.Clock) > 128 || len(v.Data) > maxFile || v.Hash != contentHash(v.Data, v.Deleted) || v.Deleted && len(v.Data) != 0 {
		return false
	}
	for k, n := range v.Clock {
		if !validID(k) || n == 0 || n > 1<<62 {
			return false
		}
	}
	return true
}
func (e *Engine) localVersion(key string, b []byte, del bool) {
	clock := map[string]uint64{}
	for _, v := range e.state.Records[key] {
		// A local edit is not an explicit resolution of unseen conflicting content.
		if len(e.state.Records[key]) > 1 && v.Hash != e.state.Baseline[key] {
			continue
		}
		for k, n := range v.Clock {
			if n > clock[k] {
				clock[k] = n
			}
		}
	}
	for _, prior := range e.state.Records[key] {
		if prior.Clock[e.id] > clock[e.id] {
			clock[e.id] = prior.Clock[e.id]
		}
	}
	clock[e.id]++
	v := Version{Clock: clock, Data: b, Deleted: del, Hash: contentHash(b, del)}
	e.state.Records[key] = merge(e.state.Records[key], v)
	e.state.Baseline[key] = v.Hash
	delete(e.state.Pending, key)
}
func (e *Engine) persist() error {
	b, err := json.Marshal(e.state)
	if err != nil { return err }
	if len(b) > maxState { return errors.New("state size limit exceeded") }
	p := filepath.Join(e.dir, "state.json")
	old, err := os.ReadFile(p)
	if err == nil && bytes.Equal(old, b) { return nil }
	if err != nil && !errors.Is(err, os.ErrNotExist) { return err }
	return atomicWrite(p, b, 0600)
}
func (e *Engine) scan() error {
	if e.cfg.Paused {
		return nil
	}
	seen := map[string]bool{}
	files := map[string][]byte{}
	total := 0
	// Complete scan before interpreting missing files as deletions; an unreadable scope never produces tombstones.
	for name, s := range e.cfg.Scopes {
		err := filepath.WalkDir(s.Root, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if p == s.Root {
				return nil
			}
			rel, _ := filepath.Rel(s.Root, p)
			rel = filepath.ToSlash(rel)
			if strings.HasPrefix(d.Name(), ".") {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			for _, x := range s.Exclude {
				if rel == x || strings.HasPrefix(rel, x+"/") {
					if d.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
			}
			if d.IsDir() {
				return nil
			}
			key := name + "/" + rel
			if _, err := e.target(key); err != nil {
				return nil
			}
			b, err := readFile(p)
			if err != nil {
				return fmt.Errorf("read %s: %w", key, err)
			}
			if e.requiresJSON(key) && !json.Valid(b) {
				return fmt.Errorf("invalid JSON in %s", key)
			}
			total += len(b)
			if total > maxState/2 || len(files) >= maxRecords {
				return errors.New("scope capacity exceeded")
			}
			seen[key] = true
			files[key] = b
			return nil
		})
		if err != nil {
			return err
		}
	}
	for key, b := range files {
		h := digest(b)
		if e.state.Pending[key] == h {
			e.state.Baseline[key] = h
			delete(e.state.Pending, key)
			e.state.Restart = true
			continue
		}
		if old, ok := e.state.Baseline[key]; !ok || old != h {
			e.localVersion(key, b, false)
		}
	}
	for key, old := range e.state.Baseline {
		if _, err := e.target(key); err != nil {
			continue
		}
		if !seen[key] && old != "deleted" {
			if e.state.Pending[key] == "deleted" {
				e.state.Baseline[key] = "deleted"
				delete(e.state.Pending, key)
				e.state.Restart = true
			} else {
				e.localVersion(key, nil, true)
			}
		}
	}
	return e.persist()
}
func (e *Engine) apply() error {
	if e.cfg.Paused {
		return nil
	}
	keys := make([]string, 0, len(e.state.Records))
	for k := range e.state.Records {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		vs := e.state.Records[key]
		if len(vs) == 0 {
			continue
		}
		v := vs[0]
		same := true
		for _, x := range vs {
			if x.Hash != v.Hash {
				same = false
			}
		}
		if !same {
			continue
		}
		p, err := e.target(key)
		if err != nil {
			continue
		}
		if e.state.Baseline[key] == v.Hash {
			continue
		} // Verify current bytes before replacing, to avoid losing a local edit after scan.
		b, err := readFile(p)
		actual := "deleted"
		if err == nil {
			actual = digest(b)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		base, known := e.state.Baseline[key]
		if !known {
			base = "deleted"
		}
		if actual != base && actual != v.Hash {
			if actual == "deleted" {
				e.localVersion(key, nil, true)
			} else {
				e.localVersion(key, b, false)
			}
			return e.persist()
		}
		e.state.Pending[key] = v.Hash
		if err = e.persist(); err != nil {
			return err
		}
		if actual != v.Hash {
			if !v.Deleted && e.requiresJSON(key) && !json.Valid(v.Data) { return fmt.Errorf("invalid JSON for %s", key) }
			if err = e.beforeRemoteWrite(); err != nil { return err }
			if v.Deleted {
				if err = safePath(p, false); err != nil && !errors.Is(err, os.ErrNotExist) {
					return err
				}
				err = os.Remove(p)
				if errors.Is(err, os.ErrNotExist) {
					err = nil
				}
			} else {
				if err = safePath(p, true); err != nil {
					return err
				}
				err = atomicWrite(p, v.Data, 0600)
			}
			if err != nil {
				return err
			}
			e.state.Restart = true
		}
		e.state.Baseline[key] = v.Hash
		delete(e.state.Pending, key)
		if err = e.persist(); err != nil {
			return err
		}
	}
	return nil
}
func (e *Engine) ingest(in map[string][]Version) error {
	if len(in) > maxRecords {
		return errors.New("too many records")
	}
	for k, vs := range in {
		if _, err := e.target(k); err != nil {
			continue
		}
		if len(vs) > 128 {
			return errors.New("too many concurrent versions")
		}
		for _, v := range vs {
			if !validVersion(v) || (!v.Deleted && e.requiresJSON(k) && !json.Valid(v.Data)) {
				return fmt.Errorf("invalid version for %s", k)
			}
		}
	} // Copy before committing, so oversized remote state cannot poison local state.
	next := make(map[string][]Version, len(e.state.Records))
	for k, vs := range e.state.Records {
		next[k] = vs
	}
	for k, vs := range in {
		if _, err := e.target(k); err != nil {
			continue
		}
		for _, v := range vs {
			next[k] = merge(next[k], v)
		}
		if len(next[k]) > 128 {
			return errors.New("conflict capacity exceeded")
		}
	}
	if len(next) > maxRecords {
		return errors.New("record capacity exceeded")
	}
	old := e.state.Records
	e.state.Records = next
	if err := e.persist(); err != nil {
		e.state.Records = old
		return err
	}
	return e.apply()
}
func checkCert(raw [][]byte, id string) error {
	if len(raw) != 1 || digest(raw[0]) != id {
		return errors.New("peer certificate pin mismatch")
	}
	c, err := x509.ParseCertificate(raw[0])
	if err != nil {
		return err
	}
	now := time.Now()
	if now.Before(c.NotBefore) || now.After(c.NotAfter) {
		return errors.New("certificate expired or not yet valid")
	}
	return nil
}
func (e *Engine) trusted(id string) bool {
	for _, p := range e.cfg.Peers {
		if p.Fingerprint == id {
			return true
		}
	}
	return false
}
// A scope is explicitly enabled locally. Optional fingerprints narrow its sharing
// to a subset of already authenticated peers.
func (e *Engine) scopeAllowsPeer(key, id string) bool {
	name, _, _ := strings.Cut(key, "/")
	s, ok := e.cfg.Scopes[name]
	if !ok || !e.trusted(id) { return false }
	if len(s.PeerFingerprints) == 0 { return true }
	for _, p := range s.PeerFingerprints { if p == id { return true } }
	return false
}
func (e *Engine) filterPeerRecords(in map[string][]Version, id string) map[string][]Version {
	out := make(map[string][]Version)
	for key, versions := range in {
		if _, err := e.target(key); err == nil && e.scopeAllowsPeer(key, id) { out[key] = versions }
	}
	return out
}
func (e *Engine) peerHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" || r.URL.Path != "/v1/state" {
		http.NotFound(w, r)
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if r.TLS == nil || len(r.TLS.PeerCertificates) != 1 || !e.trusted(digest(r.TLS.PeerCertificates[0].Raw)) {
		http.Error(w, "unauthorized", 401)
		return
	}
	if e.cfg.Paused {
		http.Error(w, "paused", 503)
		return
	}
	if err := e.scan(); err != nil {
		http.Error(w, "local scan failed", 503)
		e.lastError = err.Error()
		return
	}
	w.Header().Set("Content-Type", "application/json")
	out := e.filterPeerRecords(e.state.Records, digest(r.TLS.PeerCertificates[0].Raw))
	_ = json.NewEncoder(w).Encode(out)
}
func (e *Engine) pull(ctx context.Context, p Peer) (map[string][]Version, error) {
	t := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{e.cert}, InsecureSkipVerify: true, VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error { return checkCert(raw, p.Fingerprint) }}, DisableKeepAlives: true}
	defer t.CloseIdleConnections()
	c := &http.Client{Transport: t, Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(p.Address, "/")+"/v1/state", nil)
	if err != nil {
		return nil, err
	}
	res, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("peer HTTP %d", res.StatusCode)
	}
	var m map[string][]Version
	err = decode(res.Body, &m)
	return m, err
}
func (e *Engine) cycle(ctx context.Context) {
	e.mu.Lock()
	if e.cfg.Paused {
		e.mu.Unlock()
		return
	}
	if err := e.scan(); err != nil {
		e.lastError = err.Error()
		e.mu.Unlock()
		return
	}
	if err := e.apply(); err != nil {
		e.lastError = err.Error()
		e.mu.Unlock()
		return
	}
	e.lastError = ""
	peers := append([]Peer(nil), e.cfg.Peers...)
	e.mu.Unlock()
	for _, p := range peers {
		m, err := e.pull(ctx, p)
		e.mu.Lock()
		if !e.cfg.Paused && e.trusted(p.Fingerprint) {
			if err == nil {
				err = e.scan()
			}
			if err == nil {
				err = e.ingest(e.filterPeerRecords(m, p.Fingerprint))
			}
			if err != nil {
				e.statuses[p.Fingerprint] = err.Error()
			} else {
				e.statuses[p.Fingerprint] = "OK " + time.Now().Format(time.RFC3339)
			}
		}
		e.mu.Unlock()
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.scan(); err != nil { e.lastError = err.Error(); return }
	if err := e.apply(); err != nil { e.lastError = err.Error(); return }
	if err := e.activate(ctx); err != nil { e.lastError = err.Error(); return }
	if err := e.monitor(ctx); err != nil { e.lastError = err.Error() }
}
func (e *Engine) run(ctx context.Context) {
	for {
		e.cycle(ctx)
		t := time.NewTimer(time.Duration(e.cfg.Interval) * time.Second)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-e.trigger:
			t.Stop()
		case <-t.C:
		}
	}
}
func (e *Engine) kick() {
	select {
	case e.trigger <- struct{}{}:
	default:
	}
}
func loadEngine(dir string) (*Engine, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(abs, 0700); err != nil {
		return nil, err
	}
	abs, err = filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, err
	}
	c, id, err := identity(abs)
	if err != nil {
		return nil, err
	}
	e := &Engine{dir: abs, id: id, cert: c, csrf: randomID(), statuses: map[string]string{}, trigger: make(chan struct{}, 1), cfg: Config{Listen: "127.0.0.1:19443", Interval: 5, Scopes: map[string]Scope{}}, state: State{Records: map[string][]Version{}, Baseline: map[string]string{}, Pending: map[string]string{}}}
	f := filepath.Join(abs, "config.json")
	if err = readJSON(f, &e.cfg); errors.Is(err, os.ErrNotExist) {
		err = writeJSON(f, e.cfg)
	}
	if err != nil {
		return nil, err
	}
	if err = e.validateConfig(); err != nil {
		return nil, err
	}
	if err = readJSON(filepath.Join(abs, "state.json"), &e.state); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if e.state.Records == nil || e.state.Baseline == nil || e.state.Pending == nil {
		return nil, errors.New("invalid state")
	}
	return e, nil
}
func (e *Engine) servePeer() (net.Listener, *http.Server, error) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{e.cert}, ClientAuth: tls.RequireAnyClientCert, VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
		if len(raw) != 1 {
			return errors.New("client certificate required")
		}
		id := digest(raw[0])
		e.mu.Lock()
		defer e.mu.Unlock()
		if !e.trusted(id) {
			return errors.New("untrusted peer")
		}
		return checkCert(raw, id)
	}}
	l, err := net.Listen("tcp", e.cfg.Listen)
	if err != nil {
		return nil, nil, err
	}
	e.activeListen = e.cfg.Listen
 s := &http.Server{Handler: http.HandlerFunc(e.peerHandler), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 25 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 15 * time.Second, MaxHeaderBytes: 8192}
	return tls.NewListener(l, cfg), s, nil
}
func main() {
	if len(os.Args) > 1 && os.Args[1] == "-introspect" {
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"id": pluginID, "name": "Zoraxy Mesh", "author": "Adeel Ahmad", "url": "https://github.com/adeelahmad/zoraxy-mesh", "description": "Authenticated active-active configuration replication", "type": 1, "version_major": 0, "version_minor": 4, "version_patch": 0, "ui_path": "/ui", "permitted_api_endpoints": []any{}})
		return
	}
	var port int
	native := false
	args := os.Args[1:]
	for i, a := range args {
		if strings.HasPrefix(a, "-configure=") || a == "-configure" {
			native = true
			raw := strings.TrimPrefix(a, "-configure=")
			if a == "-configure" && i+1 < len(args) {
				raw = args[i+1]
			}
			var cfg struct {
				Port int `json:"port"`
			}
			if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
				log.Fatal(err)
			}
			port = cfg.Port
			break
		}
	}
	dir := os.Getenv("ZORAXY_MESH_STATE")
	if dir == "" {
		exe, err := os.Executable()
		if err != nil {
			log.Fatal(err)
		}
		dir = filepath.Join(filepath.Dir(exe), "mesh-state")
	}
	if port == 0 {
		fs := flag.NewFlagSet("mesh", flag.ExitOnError)
		fs.StringVar(&dir, "state", dir, "state directory")
		fs.IntVar(&port, "ui-port", 19444, "loopback UI port")
		_ = fs.Parse(args)
	}
	if port < 1 || port > 65535 {
		log.Fatal("invalid UI port")
	}
	e, err := loadEngine(dir)
	if err != nil {
		log.Fatal(err)
	}
	if native && e.cfg.Activation != nil { log.Fatal("automatic activation requires standalone mode; do not enable native plugin simultaneously") }
	l, peer, err := e.servePeer()
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ui := &http.Server{Addr: fmt.Sprintf("127.0.0.1:%d", port), Handler: e.ui(stop), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 20 * time.Second}
	ul, err := net.Listen("tcp", ui.Addr)
	if err != nil {
		log.Fatal(err)
	}
	go func() {
		if err := peer.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Print(err)
			stop()
		}
	}()
	go func() {
		if err := ui.Serve(ul); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Print(err)
			stop()
		}
	}()
	go e.run(ctx)
	log.Printf("Mesh node %s; peer %s; UI %s/ui/", e.id, l.Addr(), ui.Addr)
	<-ctx.Done()
	c, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = ui.Shutdown(c)
	_ = peer.Shutdown(c)
}