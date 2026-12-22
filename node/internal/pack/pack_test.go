package pack

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"strings"
	"testing"
)

const digest = "@sha256:7296504d4ada44b7d7ab4431e27e9f9900d8488f8d55842f4b12ae2704e16dfe"

const goodApp = `id: board
name: Board
version: 1.0.0
description: "Shows blocks: quickly"
needs: [bitcoind, lnd:readonly]
cluster: follow
open: http://{host}:3333/
ports:
  - { port: 3333, name: web, access: [lan, tailnet], to: "web:80" }
`
const goodCompose = `services:
  web:
    image: example/board:1` + digest + `
    command: ["sh", "-c", "echo $$HOME ${RAITARO_BITCOIN_URL}"]
    environment: { SECRET: "${RAITARO_SECRET}" }
    volumes: ["./data:/var/lib/board"]
    user: "1000:1001"
    depends_on: [db]
  db:
    image: example/db` + digest + `
    volumes: ["./db:/db"]
`

func pkg(app, compose string) (*Package, error) {
	return New(map[string][]byte{"app.yml": []byte(app), "compose.yml": []byte(compose)})
}

func TestCompose(t *testing.T) {
	p, err := pkg(goodApp, goodCompose)
	if err != nil {
		t.Fatal(err)
	}
	out, err := p.Compose(4, "/data/apps/board", map[string]string{"RAITARO_BITCOIN_URL": "http://10.213.4.1:8332/", "RAITARO_SECRET": "a$b"}, Devices{Paths: []string{"/dev/kfd"}, Groups: []int{44}})
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Services map[string]map[string]any
		Networks map[string]map[string]any
	}
	if err := json.Unmarshal(out, &c); err != nil {
		t.Fatal(err)
	}
	web := c.Services["web"]
	if got := web["command"].([]any)[2]; got != "echo $$HOME http://10.213.4.1:8332/" {
		t.Errorf("command %q", got)
	}
	if got := web["environment"].(map[string]any)["SECRET"]; got != "a$$b" {
		t.Errorf("a value can bring in a variable: %q", got)
	}
	if got := web["volumes"].([]any)[0].(map[string]any)["source"]; got != "/data/apps/board/data" {
		t.Errorf("volume %q", got)
	}
	if got := web["cap_drop"].([]any)[0]; got != "ALL" {
		t.Errorf("caps %q", got)
	}
	if web["extra_hosts"].([]any)[0] != "db:10.213.4.10" {
		t.Errorf("hosts %v", web["extra_hosts"])
	}
	if f := p.Folders(); f["data"] != [2]int{1000, 1001} || f["db"] != [2]int{0, 0} {
		t.Errorf("folders %v", f)
	}
}

func TestReadIsStable(t *testing.T) {
	p, err := pkg(goodApp, goodCompose)
	if err != nil {
		t.Fatal(err)
	}
	var z bytes.Buffer
	w := gzip.NewWriter(&z)
	w.Write(p.Tar())
	w.Close()
	q, err := Read(z.Bytes())
	if err != nil || q.Sum() != p.Sum() {
		t.Fatalf("%v", err)
	}
	// What raitarod's line reader gets back is a manifest again.
	if _, err := pkg(strings.Replace(string(p.AppYML()), "Shows blocks: quickly", "x", 1), goodCompose); err != nil {
		t.Error(err)
	}
}

// Everything that would let an app out of its box.
func TestRefused(t *testing.T) {
	c := func(old, new string) [2]string { return [2]string{goodApp, strings.Replace(goodCompose, old, new, 1)} }
	a := func(old, new string) [2]string { return [2]string{strings.Replace(goodApp, old, new, 1), goodCompose} }
	add := func(line string) [2]string { return c("  db:\n", "    "+line+"\n  db:\n") }
	for name, x := range map[string][2]string{
		"privileged":      add("privileged: true"),
		"host network":    add("network_mode: host"),
		"capability":      add("cap_add: [SYS_ADMIN]"),
		"device":          add("devices: [/dev/mem]"),
		"env_file":        add("env_file: /data/raitaro/secrets/x"),
		"pid":             add("pid: host"),
		"ports":           add(`ports: ["22:22"]`),
		"security_opt":    add("security_opt: [seccomp:unconfined]"),
		"build":           add("build: ."),
		"host folder":     c("./data:", "/data/lnd:"),
		"parent folder":   c("./data:", "./../lnd:"),
		"deep folder":     c("./data:", "./data/x:"),
		"named volume":    c("./data:", "data:"),
		"folder variable": c("./data:", "./${RAITARO_SECRET}:"),
		"tag only":        c("example/board:1"+digest, "example/board:1"),
		"unknown var":     c("${RAITARO_SECRET}", "${BITCOIN_RPC_PASSWORD}"),
		"var default":     c("${RAITARO_SECRET}", "${HOME:-x}"),
		"not granted":     c("${RAITARO_SECRET}", "${RAITARO_TOR}"),
		"bare dollar":     c("$$HOME", "$HOME"),
		"root by name":    c(`"1000:1001"`, "root"),
		"networks":        {goodApp, goodCompose + "networks: { default: { external: true } }\n"},
		"second document": {goodApp, goodCompose + "---\nservices: {}\n"},
		"admin macaroon":  a("lnd:readonly", "lnd"),
		"unknown need":    a("bitcoind", "docker"),
		"dump":            a("cluster: follow", "dump: web cat /etc/shadow"),
		"metrics":         a("cluster: follow", "metrics: web x.sh"),
		"id":              a("id: board", "id: ../board"),
		"low port":        a("port: 3333, name", "port: 443, name"),
		"tor access":      a("[lan, tailnet]", "[tor]"),
		"foreign link":    a("http://{host}:3333/", "https://evil.example/"),
		"other port":      a("http://{host}:3333/", "http://{host}:22/"),
		"line break":      a(`"Shows blocks: quickly"`, `"a\nsni: 443 x"`),
	} {
		if x == [2]string{goodApp, goodCompose} {
			t.Errorf("%s: the test changed nothing", name)
		}
		if _, err := pkg(x[0], x[1]); err == nil {
			t.Errorf("%s was accepted", name)
		} else {
			t.Logf("%s: %v", name, err)
		}
	}
}
