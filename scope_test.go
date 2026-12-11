package main

import (
 "context"
 "os"
 "path/filepath"
 "testing"
)

func TestSelectedPluginFilesAndPeerGrants(t *testing.T) {
 a, ar := node(t)
 b, br := node(t)
 c, _ := node(t)
 a.cfg.Scopes["proxy"] = Scope{Root: ar, Extensions: []string{".json"}, Files: []string{"cloudflare-tunnel.json"}, PeerFingerprints: []string{b.id}}
 b.cfg.Scopes["proxy"] = Scope{Root: br, Extensions: []string{".json"}, Files: []string{"cloudflare-tunnel.json"}, PeerFingerprints: []string{a.id}}
 a.cfg.Peers = []Peer{{Address:"https://127.0.0.1:1", Fingerprint:b.id},{Address:"https://127.0.0.1:2",Fingerprint:c.id}}
 put(t, ar, "cloudflare-tunnel.json", `{"token":"synthetic-test-only"}`)
 put(t, ar, "unrelated.json", `{"private":true}`)
 scan(t,a)
 l,s,err:=a.servePeer()
 if err!=nil {t.Fatal(err)}
 defer s.Close()
 go s.Serve(l)
 p:=Peer{Address:"https://"+l.Addr().String(),Fingerprint:a.id}
 b.cfg.Peers=[]Peer{p}
 records,err:=b.pull(context.Background(),p)
 if err!=nil {t.Fatal(err)}
 if len(records)!=1 {t.Fatalf("expected exactly one selected file, got %d",len(records))}
 if err=b.ingest(b.filterPeerRecords(records,a.id));err!=nil {t.Fatal(err)}
 if get(t,br,"cloudflare-tunnel.json")!=`{"token":"synthetic-test-only"}` {t.Fatal("credential file not replicated")}
 info,err:=os.Stat(filepath.Join(br,"cloudflare-tunnel.json"))
 if err!=nil || info.Mode().Perm()!=0600 {t.Fatal("credential file permissions")}
 denied,err:=c.pull(context.Background(),p)
 if err!=nil || len(denied)!=0 {t.Fatalf("restricted peer received records: %v",err)}
 if len(b.filterPeerRecords(records,c.id))!=0 {t.Fatal("unapproved source accepted")}
}

func TestIdleStateDoesNotRewrite(t *testing.T) {
 e,r:=node(t)
 put(t,r,"a.json",`{"ok":true}`)
 scan(t,e)
 p:=filepath.Join(e.dir,"state.json")
 before,err:=os.Stat(p)
 if err!=nil {t.Fatal(err)}
 scan(t,e)
 after,err:=os.Stat(p)
 if err!=nil {t.Fatal(err)}
 if !os.SameFile(before,after) {t.Fatal("unchanged state replaced")}
}
