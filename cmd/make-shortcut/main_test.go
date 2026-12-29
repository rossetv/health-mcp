package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestWritesAPropertyListWhereItIsTold(t *testing.T) {
	out := filepath.Join(t.TempDir(), "health.shortcut")
	if err := run([]string{"-o", out}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(out)
	if err != nil || !bytes.HasPrefix(data, []byte("<?xml")) {
		t.Errorf("file: %v", err)
	}
	if run(nil) == nil {
		t.Error("no -o is not an error")
	}
}
