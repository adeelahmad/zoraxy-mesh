package main

import (
	"encoding/json"
	"html/template"
	"net/http"
 "net"
 "strconv"
 "sort"
	"path/filepath"
	"strings"
)

var page = template.Must(template.New("dashboard").Parse(`<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Zoraxy Mesh</title><style>body{font:15px system-ui,sans-serif;max-width:960px;margin:28px auto;padding:0 20px;color:#203040;background:#f5f7fa}section{background:white;border:1px solid #dce2e8;border-radius:10px;padding:18px;margin:16px 0}code{overflow-wrap:anywhere}input,textarea,button{font:inherit;padding:8px;margin:4px}input{max-width:95%}button{cursor:pointer}pre{white-space:pre-wrap;overflow-wrap:anywhere}label{display:block}h1{font-size:27px}small{color:#526477}.warn{color:#9a4800}</style></head><body><h1>Zoraxy Mesh</h1><p>Authenticated peer-to-peer configuration replication</p><section><h2>Local identity</h2><code>{{.ID}}</code><p>Listener: {{.Config.Listen}} · Interval: {{.Config.Interval}}s · Paused: {{.Config.Paused}}</p><form method="post" action="action"><input type="hidden" name="csrf" value="{{.CSRF}}"><label>Peer binding IP <select name="bind_host">{{range .Bindings}}<option value="{{.Host}}" {{if .Selected}}selected{{end}}>{{.Label}}</option>{{end}}</select></label><label>Peer port <input type="number" name="bind_port" min="1" max="65535" value="{{.BindPort}}" required></label><button name="op" value="binding">Save binding</button><small>Restart the plugin to apply. All interfaces includes LAN and potentially WAN; restrict access with your firewall. Management UI remains local.</small></form>{{if .BindingPending}}<p class="warn">Binding saved; restart plugin to apply. Active listener: {{.ActiveListen}}</p>{{end}}{{if .Restart}}<p class="warn">Remote changes require activation. Automatic activation, if configured, will retry until successful; otherwise review and reload affected applications.</p>{{end}}{{if .Error}}<p class="warn">{{.Error}}</p>{{end}}<form method="post" action="action"><input type="hidden" name="csrf" value="{{.CSRF}}"><button name="op" value="sync">Sync now</button><button name="op" value="pause">Toggle pause</button><button name="op" value="ack">Acknowledge reload</button></form></section><section><h2>Peers</h2>{{range .Peers}}<p><code>{{.Address}}</code><br><small>{{.Fingerprint}} · {{.Status}}</small></p><form method="post" action="action"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="fingerprint" value="{{.Fingerprint}}"><button name="op" value="remove">Remove peer</button></form>{{else}}<p>No peers configured.</p>{{end}}<form method="post" action="action"><input type="hidden" name="csrf" value="{{.CSRF}}"><label>Peer URL <input name="address" placeholder="https://192.168.1.20:19443" size="45" required></label><label>Verified certificate fingerprint <input name="fingerprint" size="66" required></label><button name="op" value="add">Add trusted peer</button></form><small>Exchange and verify fingerprints separately. Pair in both directions.</small></section><section><h2>Synchronization scopes</h2>{{range $name,$scope:=.Config.Scopes}}<p><b>{{$name}}</b> <code>{{$scope.Root}}</code> · {{$scope.Extensions}}{{if $scope.Files}} · Selected files: {{$scope.Files}}{{end}}{{if $scope.PeerFingerprints}} · Restricted peers: {{len $scope.PeerFingerprints}}{{end}}</p>{{else}}<p>No scopes configured. Stop the plugin and edit its local config.json before pairing.</p>{{end}}<p><small>{{.Dir}}</small></p></section><section><h2>Conflicts ({{len .Conflicts}})</h2>{{range .Conflicts}}<h3>{{.Key}}</h3>{{range .Versions}}<form method="post" action="action"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="key" value="{{.Key}}"><input type="hidden" name="version" value="{{.ID}}"><code>{{.Hash}}</code> {{if .Deleted}}(deletion){{end}}<pre>{{.Clock}}</pre><button name="op" value="resolve">Select this version</button></form>{{end}}{{else}}<p>No unresolved conflicts.</p>{{end}}<small>Conflicting files remain unchanged on disk until resolution. Candidate content is kept in private mesh state.</small></section></body></html>`))

type bindingOption struct { Host, Label string; Selected bool }
func bindingOptions(current string) []bindingOption {
 host, _, _ := net.SplitHostPort(current)
 out := []bindingOption{{"0.0.0.0","All IPv4 interfaces (0.0.0.0)",host=="0.0.0.0"},{"::","All interfaces (IPv6 / dual-stack where supported)",host=="::"||host==""}}
 seen:=map[string]bool{"0.0.0.0":true,"::":true}
 interfaces,_:=net.Interfaces()
 for _, nic:=range interfaces {
  if nic.Flags & net.FlagUp == 0 {continue}
  addrs,_:=nic.Addrs()
  for _, addr:=range addrs {
   ip,_,err:=net.ParseCIDR(addr.String());if err!=nil||ip.IsUnspecified()||ip.IsMulticast(){continue}
   h:=ip.String();if ip.To4()==nil&&ip.IsLinkLocalUnicast(){h+="%"+nic.Name}
   if seen[h]{continue};seen[h]=true
   out=append(out,bindingOption{h,nic.Name+" — "+h,h==host})
  }
 }
 if !seen[host]&&host!="" {out=append(out,bindingOption{host,"Current (not detected): "+host,true})}
 sort.Slice(out[2:],func(i,j int)bool{return out[i+2].Label<out[j+2].Label})
 return out
}
func bindingAddress(current,host,port string)(string,bool){
 n,err:=strconv.Atoi(port);if err!=nil||n<1||n>65535{return "",false}
 for _,o:=range bindingOptions(current){if o.Host==host{return net.JoinHostPort(host,strconv.Itoa(n)),true}}
 return "",false
}
type peerView struct {
	Peer
	Status string
}
type versionView struct {
	Key, ID, Hash, Clock string
	Deleted              bool
}
type conflictView struct {
	Key      string
	Versions []versionView
}

func (e *Engine) ui(stop func()) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'self'")
		if r.URL.Path == "/ui" || r.URL.Path == "/ui/" || r.URL.Path == "/" {
			if r.Method != "GET" {
				http.Error(w, "method", 405)
				return
			}
			e.mu.Lock()
			defer e.mu.Unlock()
			v := struct {
				ID, CSRF, Dir, Error string
				Config               Config
 Bindings []bindingOption
 BindPort, ActiveListen string
 BindingPending bool
				Restart              bool
				Peers                []peerView
				Conflicts            []conflictView
			}{ID: e.id, CSRF: e.csrf, Dir: e.dir, Error: e.lastError, Config: e.cfg, Restart: e.state.Restart}
			v.Bindings = bindingOptions(e.cfg.Listen)
 _,v.BindPort,_=net.SplitHostPort(e.cfg.Listen)
 v.ActiveListen=e.activeListen
 v.BindingPending=e.activeListen!="" && e.activeListen!=e.cfg.Listen
 for _, p := range e.cfg.Peers {
				v.Peers = append(v.Peers, peerView{p, e.statuses[p.Fingerprint]})
			}
			for k, vs := range e.state.Records {
				if len(vs) < 2 {
					continue
				}
				different := false
				for _, x := range vs {
					if x.Hash != vs[0].Hash {
						different = true
					}
				}
				if !different {
					continue
				}
				c := conflictView{Key: k}
				for _, x := range vs {
					clock, _ := json.Marshal(x.Clock)
					c.Versions = append(c.Versions, versionView{k, versionID(x), x.Hash, string(clock), x.Deleted})
				}
				v.Conflicts = append(v.Conflicts, c)
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_ = page.Execute(w, v)
			return
		}
		if r.URL.Path != "/ui/action" && r.URL.Path != "/action" {
			http.NotFound(w, r)
			return
		}
		if r.Method != "POST" {
			http.Error(w, "method", 405)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 8192)
		if err := r.ParseForm(); err != nil || r.Form.Get("csrf") != e.csrf {
			http.Error(w, "invalid request", 403)
			return
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		old := e.cfg
		old.Peers = append([]Peer(nil), e.cfg.Peers...)
		op := r.Form.Get("op")
		var err error
		switch op {
		case "binding":
 address,ok:=bindingAddress(e.cfg.Listen,r.Form.Get("bind_host"),r.Form.Get("bind_port"))
 if !ok {http.Error(w,"invalid binding",400);return}
 e.cfg.Listen=address
 case "sync":
			e.kick()
		case "pause":
			e.cfg.Paused = !e.cfg.Paused
		case "ack":
			if e.cfg.Activation != nil { http.Error(w, "automatic activation must complete successfully", 409); return }
			e.state.Restart = false
			err = e.persist()
		case "add":
			p := Peer{strings.TrimRight(strings.TrimSpace(r.Form.Get("address")), "/"), strings.ToLower(strings.TrimSpace(r.Form.Get("fingerprint")))}
			e.cfg.Peers = append(e.cfg.Peers, p)
		case "remove":
			p := r.Form.Get("fingerprint")
			out := []Peer{}
			for _, x := range e.cfg.Peers {
				if x.Fingerprint != p {
					out = append(out, x)
				}
			}
			e.cfg.Peers = out
		case "resolve":
			key, id := r.Form.Get("key"), r.Form.Get("version")
			if e.cfg.Paused {
				http.Error(w, "resume before resolving", 409)
				return
			}
			if err = e.scan(); err != nil {
				break
			}
			found := false
			for _, x := range e.state.Records[key] {
				if versionID(x) == id {
					clock := map[string]uint64{}
					for _, y := range e.state.Records[key] {
						for n, c := range y.Clock {
							if c > clock[n] {
								clock[n] = c
							}
						}
					}
					clock[e.id]++
					x.Clock = clock
					e.state.Records[key] = []Version{x}
					found = true
					break
				}
			}
			if !found {
				http.Error(w, "version no longer present", 409)
				return
			}
			if err = e.persist(); err == nil {
				err = e.apply()
			}
		default:
			http.Error(w, "unknown action", 400)
			return
		}
		if err == nil && (op == "add" || op == "remove" || op == "pause" || op == "binding") {
			err = e.validateConfig()
			if err == nil {
				err = writeJSON(filepath.Join(e.dir, "config.json"), e.cfg)
			}
			if err != nil {
				e.cfg = old
			}
		}
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		e.kick()
		w.Header().Set("Location", "./")
		w.WriteHeader(http.StatusSeeOther)
	})
}