package node

import "testing"

func TestUsageParsing(t *testing.T) {
	busy, total := cpuTicks("cpu  100 5 50 800 20 3 2 10 7 0\ncpu0 1 2 3\n")
	if busy != 170 || total != 990 {
		t.Errorf("%d of %d", busy, total)
	}
	in, out := netBytes("Inter-|  Receive | Transmit\n face |bytes\n    lo: 9 0 0 0 0 0 0 0 9 0\n  eth0:100 1 0 0 0 0 0 0 200 2 0\nrta-0: 5 0 0 0 0 0 0 0 5 0\n",
		func(name string) bool { return name == "eth0" })
	if in != 100 || out != 200 {
		t.Errorf("%d in, %d out", in, out)
	}
	if v := keyed("MemTotal:  8000 kB\nMemAvailable:  5000 kB\n", "MemAvailable:"); v != 5000 {
		t.Error(v)
	}
	if rate(5, 10, 1) != 0 || rate(20, 10, 5) != 2 || rate(20, 10, 0) != 0 {
		t.Error("rate")
	}
}
