package main

import (
 "context"
 "net/http"
 "net/http/httptest"
 "os"
 "testing"
)

func TestActivationSuccess(t *testing.T) {
 a, ar:=node(t)
 b, br:=node(t)
 server:=httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){if r.Host!="mesh-health.example.test"{w.WriteHeader(404);return};w.WriteHeader(204)}))
 defer server.Close()
 b.cfg.Activation=&Activation{Drain:[]string{"/bin/true"},Reload:[]string{"/bin/true"},Resume:[]string{"/bin/true"},HealthURL:server.URL,HealthHost:"mesh-health.example.test",HealthStatus:204,TimeoutSeconds:2}
 if err:=b.validateConfig();err!=nil{t.Fatal(err)}
 put(t,ar,"app.json",`{"ok":true}`);scan(t,a);syncFrom(t,b,a)
 if !b.state.Restart || !b.drained || get(t,br,"app.json")!=`{"ok":true}`{t.Fatal("write did not drain and mark activation")}
 if err:=b.activate(context.Background());err!=nil{t.Fatal(err)}
 if b.state.Restart||b.drained{t.Fatal("activation not cleared")}
 persisted,err:=loadEngine(b.dir);if err!=nil{t.Fatal(err)}
 if persisted.state.Restart{t.Fatal("activation not persisted")}
}
func TestFailedDrainPreventsWrite(t *testing.T){
 a,ar:=node(t); b,br:=node(t)
 b.cfg.Activation=&Activation{Drain:[]string{"/bin/false"},Reload:[]string{"/bin/true"},Resume:[]string{"/bin/true"},HealthURL:"http://127.0.0.1:1",TimeoutSeconds:1}
 put(t,ar,"app.json",`{"ok":true}`);scan(t,a)
 if err:=b.ingest(a.state.Records);err==nil{t.Fatal("drain failure ignored")}
 if _,err:=os.Stat(br+"/app.json");!os.IsNotExist(err){t.Fatal("file written despite drain failure")}
 if !b.state.Restart{t.Fatal("activation not marked")}
}
func TestFailedReadinessKeepsActivationPending(t *testing.T){
 b,_:=node(t)
 server:=httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){w.WriteHeader(503)}));defer server.Close()
 b.cfg.Activation=&Activation{Drain:[]string{"/bin/true"},Reload:[]string{"/bin/true"},Resume:[]string{"/bin/false"},HealthURL:server.URL,TimeoutSeconds:1}
 b.state.Restart=true
 if err:=b.activate(context.Background());err==nil{t.Fatal("failed readiness accepted")}
 if !b.state.Restart||!b.drained{t.Fatal("failed activation must remain pending and drained")}
}
func TestActivationRejectsNonlocalHealth(t *testing.T){
 a:=&Activation{Reload:[]string{"/bin/true"},HealthURL:"http://192.0.2.1:8080"}
 if a.validate()==nil{t.Fatal("nonlocal health endpoint allowed")}
}
func TestValidateConfigJSON(t *testing.T){
 a,ar:=node(t); b,_:=node(t)
 for _,e:=range []*Engine{a,b}{s:=e.cfg.Scopes["proxy"];s.Extensions=[]string{".config"};s.ValidateJSON=true;e.cfg.Scopes["proxy"]=s}
 put(t,ar,"app.config","not json")
 if err:=a.scan();err==nil{t.Fatal("invalid configuration accepted")}
}
