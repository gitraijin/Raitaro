package pack

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestMedia(t *testing.T) {
	app := strings.Replace(goodApp, "needs: [bitcoind, lnd:readonly]", "needs: [bitcoind, internet, media]\nknows: [transmission]", 1)
	p, err := pkg(app, goodCompose)
	if err != nil {
		t.Fatal(err)
	}
	out, err := p.Compose(7, "/d", p.Values(7, "signet", "s", ""), Devices{})
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Services map[string]struct {
			Networks    map[string]map[string]string
			ExtraHosts  []string `json:"extra_hosts"`
			Environment map[string]string
		}
		Networks map[string]map[string]any
	}
	json.Unmarshal(out, &c)
	web, db := c.Services["web"], c.Services["db"]
	if web.Networks["media"]["ipv4_address"] != MediaAddr("board") || !slices.Contains(web.ExtraHosts, "transmission:"+MediaAddr("transmission")) || !strings.HasSuffix(web.Environment["NO_PROXY"], ",transmission") {
		t.Errorf("web: %+v", web)
	}
	if db.Networks["media"] != nil || strings.Contains(db.Environment["NO_PROXY"], "transmission") {
		t.Errorf("the database is in the shared network: %+v", db)
	}
	if c.Networks["media"]["name"] != MediaNet || c.Networks["media"]["external"] != true {
		t.Errorf("networks: %v", c.Networks)
	}
	seen := map[string]string{}
	for _, id := range []string{"transmission", "jellyfin", "radarr", "sonarr", "prowlarr", "seerr", "audiobookshelf", "navidrome", "metube", "komga", "romm"} {
		if other := seen[MediaAddr(id)]; other != "" {
			t.Errorf("%s and %s have one address", id, other)
		}
		seen[MediaAddr(id)] = id
	}
	for _, bad := range []string{
		strings.Replace(app, ", media]", "]", 1),                   // knows without media
		strings.Replace(app, "[transmission]", "[db]", 1),          // a service of its own
		strings.Replace(app, "[transmission]", "[board]", 1),       // itself
		strings.Replace(app, "[transmission]", `["x:1.2.3.4"]`, 1), // no id
	} {
		if _, err := pkg(bad, goodCompose); err == nil {
			t.Errorf("accepted: %s", bad)
		}
	}
}
