package main

import (
	"io"
	"testing"
)

func TestRunRejectsIncompleteOrUnknownInput(t *testing.T) {
	base := []string{"--uri", "mongodb://127.0.0.1:1", "--database", "test", "--tenant", "acme"}
	for _, args := range [][]string{nil, base[:2], append(base[:4:4], "--plan", "pro"), append(base[:4:4], "--apply"), append(base[:6:6], "--plan", "gold"), append(base[:6:6], "--apply"), append(base[:6:6], "--usage"), append(base[:4:4], "--usage", "--apply")} {
		if err := run(args, io.Discard); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
}
