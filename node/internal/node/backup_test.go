package node

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"raitaro/internal/api"
)

func TestCheckTarget(t *testing.T) {
	for _, c := range []struct {
		t    api.BackupTarget
		want string
	}{
		{api.BackupTarget{Kind: "disk", Disk: "sdb"}, ""},
		{api.BackupTarget{Kind: "disk", Disk: "../sda"}, "choose"},
		{api.BackupTarget{Kind: "sftp", Address: "nas.lan:2222", User: "alice", Path: "/volume1/backup/"}, ""},
		{api.BackupTarget{Kind: "sftp", Address: "192.168.1.5", User: "alice"}, ""},
		{api.BackupTarget{Kind: "sftp", Address: "-oProxyCommand=x", User: "alice"}, "address"},
		{api.BackupTarget{Kind: "sftp", Address: "nas", User: "-l x"}, "user"},
		{api.BackupTarget{Kind: "sftp", Address: "nas:99999", User: "alice"}, "port"},
		{api.BackupTarget{Kind: "sftp", Address: "nas", User: "alice", Path: "a/../b"}, "folder"},
		{api.BackupTarget{Kind: "smb", Address: "nas", User: "alice", Path: "share/sub", Secret: "a,b c"}, ""},
		{api.BackupTarget{Kind: "smb", Address: "nas", User: "alice"}, "share"},
		{api.BackupTarget{Kind: "smb", Address: "nas", User: "alice", Path: "x", Secret: "a\nb"}, "password"},
		{api.BackupTarget{Kind: "s3", Address: "s3.example.com", Path: "bucket", User: "id", Secret: "k"}, ""},
		{api.BackupTarget{Kind: "s3", Address: "ftp://x", Path: "bucket", User: "id", Secret: "k"}, "https"},
		{api.BackupTarget{Kind: "rest", Address: "http://10.0.0.2:8010/"}, ""},
		{api.BackupTarget{Kind: "rest", Address: "http://a:b@10.0.0.2"}, "https"},
		{api.BackupTarget{Kind: "tape"}, "kind"},
	} {
		err := checkTarget(&c.t)
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%+v: %v", c.t, err)
		}
	}
}

func TestBackupDue(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	at := func(h int) int64 { return now.Add(time.Duration(h) * time.Hour).Unix() }
	for _, c := range []struct {
		s    api.BackupState
		now  time.Time
		want bool
	}{
		{api.BackupState{}, now, true},
		{api.BackupState{At: at(-6), Tried: at(-6)}, now, false},                       // 04:00 today
		{api.BackupState{At: at(-8), Tried: at(-8)}, now, true},                        // 02:00, before today's time
		{api.BackupState{At: at(-30), Tried: at(0) - 600}, now, false},                 // failed ten minutes ago
		{api.BackupState{At: at(-30), Tried: at(-2)}, now, true},                       // failed two hours ago
		{api.BackupState{At: at(-24), Tried: at(-24)}, now.Add(-8 * time.Hour), false}, // 02:00: yesterday's is there
	} {
		if got := backupDue(c.now, c.s, 10); got != c.want {
			t.Errorf("%+v at %v: %v", c.s, c.now, got)
		}
	}
}

func TestRounds(t *testing.T) {
	list := []snapshot{{ID: "a", Tags: []string{"node", "run-100"}}, {ID: "b", Tags: []string{"btcpay", "run-200"}}, {ID: "c", Tags: []string{"btcpay", "run-200"}}}
	list[1].Summary.Size, list[2].Summary.Size = 5, 7
	got := rounds(list)
	if len(got) != 2 || got[0].At != 200 || got[0].Sets["btcpay"] != 12 || got[1].Sets["node"] != 0 {
		t.Errorf("%+v", got)
	}
}

func TestStatusLines(t *testing.T) {
	var seen []float64
	var out strings.Builder
	b := &statusLines{out: &bytes.Buffer{}, report: func(f float64) { seen = append(seen, f) }}
	for _, part := range []string{`{"message_type":"status","percent_done":0.5}` + "\n" + `{"message_ty`, `pe":"summary","x":1}` + "\n"} {
		b.Write([]byte(part))
	}
	out.Write(b.out.Bytes())
	if len(seen) != 1 || seen[0] != .5 || !strings.Contains(out.String(), "summary") {
		t.Errorf("%v %q", seen, out.String())
	}
}

func TestResticError(t *testing.T) {
	if got := resticError(`{"message_type":"exit_error","code":1,"message":"Fatal: unable to open"}`+"\n", os.ErrInvalid); got != "unable to open" {
		t.Error(got)
	}
}

func TestPauseLinks(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "state.json")
	os.WriteFile(file, []byte(`{"service_key":"ab","connections":[{"id":"x","budget_sat":9007199254740993,"revoked":false}]}`), 0o600)
	if os.Getuid() != 0 { // the file keeps its owner, which only root may set to another
		t.Log("as the user of the test")
	}
	if err := pauseLinks(dir); err != nil {
		t.Fatal(err)
	}
	var s struct {
		Key   string `json:"service_key"`
		Links []struct {
			Budget int64 `json:"budget_sat"`
			Paused bool
		} `json:"connections"`
	}
	data, _ := os.ReadFile(file)
	if json.Unmarshal(data, &s) != nil || s.Key != "ab" || len(s.Links) != 1 || !s.Links[0].Paused || s.Links[0].Budget != 9007199254740993 {
		t.Errorf("%s", data)
	}
}

func TestWithin(t *testing.T) {
	stuck := make(chan struct{})
	defer close(stuck)
	begun := time.Now()
	err := within(context.Background(), 20*time.Millisecond, func(context.Context) error { <-stuck; return nil })
	if err != errTooLong || time.Since(begun) > time.Second {
		t.Error(err, time.Since(begun))
	}
	if err := within(context.Background(), time.Second, func(context.Context) error { return nil }); err != nil {
		t.Error(err)
	}
}

func TestServesTarget(t *testing.T) {
	own := []string{"10.0.0.5"}
	for _, c := range []struct {
		set, kind, address string
		want               bool
	}{
		{filesSet, "smb", "10.0.0.5:4450", true},
		{filesSet, "smb", "10.0.0.5", true},
		{filesSet, "smb", "nas.local", false},
		{filesSet, "rest", "http://10.0.0.5:8010", false},
		{filesSet, "sftp", "10.0.0.5", false},
		{"node", "smb", "10.0.0.5", false},
	} {
		if got := servesTarget(c.set, api.BackupTarget{Kind: c.kind, Address: c.address}, own); got != c.want {
			t.Errorf("%+v: %v", c, got)
		}
	}
}

func TestClaimApp(t *testing.T) {
	n := &Node{}
	free, err := n.claimApp("x", "restore")
	if err != nil || !n.appBusy("x") {
		t.Fatal(err)
	}
	if n.startApp("x", "start", true) == nil {
		t.Error("the app was started in the middle of a restore")
	}
	if _, err := n.claimApp("x", "restore"); err == nil {
		t.Error("claimed twice")
	}
	free()
	if n.appBusy("x") {
		t.Error("still busy")
	}
}
