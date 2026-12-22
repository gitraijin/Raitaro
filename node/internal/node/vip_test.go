package node

import "testing"

func TestDefaultIface(t *testing.T) {
	out := "default via 10.55.0.1 dev ens3 proto dhcp src 10.55.0.10 metric 100\n"
	if got := defaultIfaceFrom(out); got != "ens3" {
		t.Errorf("got %q", got)
	}
	if got := defaultIfaceFrom(""); got != "" {
		t.Errorf("got %q", got)
	}
}
