package main
import ("testing";"net/http/httptest";"net/http";"net/url";"strings")
func TestBindingSettings(t *testing.T){
 e,_:=node(t)
 h:=e.ui(func(){})
 w:=httptest.NewRecorder();h.ServeHTTP(w,httptest.NewRequest("GET","/ui/",nil))
 if w.Code!=200||!strings.Contains(w.Body.String(),"All IPv4 interfaces"){t.Fatal("missing interface dropdown")}
 for _,host:=range []string{"0.0.0.0","::"}{
  form:=url.Values{"csrf":{e.csrf},"op":{"binding"},"bind_host":{host},"bind_port":{"19443"}}
  r:=httptest.NewRequest("POST","/ui/action",strings.NewReader(form.Encode()));r.Header.Set("Content-Type","application/x-www-form-urlencoded")
  w=httptest.NewRecorder();h.ServeHTTP(w,r)
  if w.Code!=http.StatusSeeOther{t.Fatal(w.Code,w.Body.String())}
 }
 if e.cfg.Listen!="[::]:19443"{t.Fatal(e.cfg.Listen)}
 if _,ok:=bindingAddress(e.cfg.Listen,"not-a-local-interface","19443");ok{t.Fatal("invalid address accepted")}
 if _,ok:=bindingAddress(e.cfg.Listen,"0.0.0.0","65536");ok{t.Fatal("invalid port accepted")}
}
