package main

import (
	"strings"
	"testing"
)

func TestHeadLines(t *testing.T) {
	if got := headLines(false, 15); len(got) != 2 || !strings.Contains(got[0], "RAITARO") {
		t.Errorf("a small screen shows the name only: %q", got)
	}
	got := headLines(false, 16)
	if len(got) != 16 {
		t.Fatalf("%d lines", len(got))
	}
	for _, l := range got[:13] {
		if strings.Trim(l, " █▀▄") != "" || len([]rune(l)) > 24 {
			t.Errorf("not in the console font, or too wide: %q", l)
		}
	}
}
