package node

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A cluster of an older version gets the setting once; the others stay.
func TestPatroniSettings(t *testing.T) {
	conf, patches := map[string]any{"ttl": 20.0}, 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pw, _ := r.BasicAuth(); pw != "p" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == "PATCH" {
			var in map[string]any
			json.NewDecoder(r.Body).Decode(&in)
			maps.Copy(conf, in)
			patches++
		}
		json.NewEncoder(w).Encode(conf)
	}))
	defer s.Close()
	for i, want := range []bool{false, true} {
		if done, err := patroniSettings(context.Background(), s.URL, "p"); err != nil || done != want {
			t.Errorf("round %d: %v %v", i, done, err)
		}
	}
	if patches != 1 || conf["ttl"] != 20.0 || conf[stopTimeoutKey] != 30.0 {
		t.Error(patches, conf)
	}
	if _, err := patroniSettings(context.Background(), s.URL, "wrong"); err == nil {
		t.Error("a refusal went unnoticed")
	}
}
