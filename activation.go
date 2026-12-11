package main

import (
 "context"
 "errors"
 "fmt"
 "io"
 "net"
 "net/http"
 "net/url"
 "os/exec"
 "path/filepath"
 "time"
)

// Activation is configured by the local administrator only; it is never replicated.
type Activation struct {
 Drain []string `json:"drain,omitempty"`
 Reload []string `json:"reload"`
 Resume []string `json:"resume,omitempty"`
 HealthURL string `json:"health_url"`
 HealthHost string `json:"health_host,omitempty"`
 HealthStatus int `json:"health_status,omitempty"`
 TimeoutSeconds int `json:"timeout_seconds,omitempty"`
 MonitorConnector bool `json:"monitor_connector,omitempty"`
}

func (a *Activation) validate() error {
 if a == nil { return nil }
 if len(a.Reload)==0 || (len(a.Drain)==0)!=(len(a.Resume)==0) || (a.MonitorConnector && len(a.Drain)==0) {
  return errors.New("activation requires reload and paired drain/resume commands")
 }
 for _, cmd := range [][]string{a.Drain,a.Reload,a.Resume} {
  if len(cmd)>0 && !filepath.IsAbs(cmd[0]) { return errors.New("activation executable must be an absolute path") }
 }
 u, err := url.Parse(a.HealthURL)
 if err != nil || u.Scheme!="http" || u.User!=nil || u.Hostname()=="" || u.Fragment!="" { return errors.New("activation health URL must be local HTTP") }
 ip := net.ParseIP(u.Hostname())
 if ip==nil || !ip.IsLoopback() { return errors.New("activation health URL must use a literal loopback address") }
 if a.HealthStatus!=0 && (a.HealthStatus<200 || a.HealthStatus>499) { return errors.New("invalid health status") }
 if a.TimeoutSeconds<0 || a.TimeoutSeconds>300 { return errors.New("activation timeout must be 0..300 seconds") }
 return nil
}

func (a *Activation) timeout() time.Duration {
 if a.TimeoutSeconds==0 { return 45*time.Second }
 return time.Duration(a.TimeoutSeconds)*time.Second
}

func (a *Activation) command(ctx context.Context, argv []string) error {
 if len(argv)==0 { return nil }
 c, cancel := context.WithTimeout(ctx,a.timeout()); defer cancel()
 cmd := exec.CommandContext(c,argv[0],argv[1:]...)
 cmd.Stdout=io.Discard
 cmd.Stderr=io.Discard
 if err:=cmd.Run(); err!=nil { return fmt.Errorf("local activation command %s: %w",filepath.Base(argv[0]),err) }
 return nil
}

func (a *Activation) probe(ctx context.Context) error {
 client:=&http.Client{Timeout:3*time.Second,Transport:&http.Transport{Proxy:nil,DisableKeepAlives:true},CheckRedirect:func(*http.Request,[]*http.Request)error{return http.ErrUseLastResponse}}
 req,err:=http.NewRequestWithContext(ctx,"GET",a.HealthURL,nil)
 if err!=nil{return err}
 if a.HealthHost!=""{req.Host=a.HealthHost}
 res,err:=client.Do(req);if err!=nil{return err};defer res.Body.Close()
 status:=a.HealthStatus;if status==0{status=200};if res.StatusCode!=status{return fmt.Errorf("local readiness returned %d; expected %d",res.StatusCode,status)}
 return nil
}

func (a *Activation) health(ctx context.Context) error {
 c,cancel:=context.WithTimeout(ctx,a.timeout()); defer cancel()
 client:=&http.Client{Timeout:3*time.Second,Transport:&http.Transport{Proxy:nil,DisableKeepAlives:true},CheckRedirect:func(*http.Request,[]*http.Request)error{return http.ErrUseLastResponse}}
 status:=a.HealthStatus; if status==0 { status=200 }
 for {
  req,err:=http.NewRequestWithContext(c,"GET",a.HealthURL,nil)
  if err!=nil{return err}
  if a.HealthHost!=""{req.Host=a.HealthHost}
  if res,err:=client.Do(req);err==nil {
   res.Body.Close()
   if res.StatusCode==status{return nil}
  }
  select{case <-c.Done():return fmt.Errorf("local readiness check failed: %w",c.Err());case <-time.After(time.Second):}
 }
}

// Called with engine lock held. Stop the local connector before modifying live files.
// Persist the restart obligation before the first write; failures leave it outstanding.
func (e *Engine) beforeRemoteWrite() error {
 a:=e.cfg.Activation
 if a==nil{return nil}
 if !e.state.Restart {
  e.state.Restart=true
  if err:=e.persist();err!=nil{e.state.Restart=false;return err}
 }
 if e.drained{return nil}
 if err:=a.command(context.Background(),a.Drain);err!=nil{return err}
 e.drained=true
 return nil
}

// Called only after a successful full local scan/apply and peer reconciliation.
func (e *Engine) activate(ctx context.Context) error {
 a:=e.cfg.Activation
 if a==nil || !e.state.Restart || e.cfg.Paused{return nil}
 if len(e.state.Pending)!=0{return errors.New("activation waiting for pending writes")}
 if !e.drained {
  if err:=a.command(ctx,a.Drain);err!=nil{return err}
  e.drained=true
 }
 if err:=a.command(ctx,a.Reload);err!=nil{return err}
 if err:=a.health(ctx);err!=nil{return err}
 if err:=a.command(ctx,a.Resume);err!=nil{e.drained=false;return err}
 e.drained=false
 e.monitorInitialized=true
 e.state.Restart=false
 if err:=e.persist();err!=nil{e.state.Restart=true;return err}
 return nil
}

// Optional runtime monitor: a disconnected local origin should not keep a
// connector advertising a functioning service. This is local, not consensus.
func (e *Engine) monitor(ctx context.Context) error {
 a:=e.cfg.Activation
 if a==nil||!a.MonitorConnector||e.state.Restart||e.cfg.Paused{return nil}
 if !e.monitorInitialized {
  if !e.drained {
   if err:=a.command(ctx,a.Drain);err!=nil{return err}
   e.drained=true
  }
  e.monitorInitialized=true
 }
 if err:=a.probe(ctx);err!=nil {
  if !e.drained {
   if drainErr:=a.command(ctx,a.Drain);drainErr!=nil{return fmt.Errorf("readiness failed; connector drain also failed: %w",drainErr)}
   e.drained=true
  }
  return fmt.Errorf("connector drained: %w",err)
 }
 if e.drained {
  if err:=a.command(ctx,a.Resume);err!=nil{e.monitorInitialized=false; e.drained=false;return err}
  e.drained=false
 }
 return nil
}
