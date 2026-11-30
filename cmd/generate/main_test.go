package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestRunSameSeedWritesIdenticalFiles(t *testing.T) {
	dir := t.TempDir()

	// generate runs the command into dir/name and returns both files.
	generate := func(name, seed string) (csvOut, truthOut []byte) {
		t.Helper()
		out := filepath.Join(dir, name, "events.csv")
		if err := run(t.Context(), []string{"-cases", "300", "-seed", seed, "-out", out}, io.Discard); err != nil {
			t.Fatalf("run(seed %s) error: %v", seed, err)
		}
		return readFile(t, out), readFile(t, filepath.Join(dir, name, "ground_truth.json"))
	}

	csvA, truthA := generate("a", "7")
	csvB, truthB := generate("b", "7")
	csvC, _ := generate("c", "8")

	if !bytes.Equal(csvA, csvB) {
		t.Error("same seed wrote different CSV files")
	}
	if !bytes.Equal(truthA, truthB) {
		t.Error("same seed wrote different ground truth files")
	}
	if bytes.Equal(csvA, csvC) {
		t.Error("different seeds wrote identical CSV files")
	}
}

func TestRunRejectsBadInput(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{"unknown flag", []string{"-nope"}},
		{"badly formatted start date", []string{"-start", "05/01/2026"}},
		{"zero cases", []string{"-cases", "0"}},
		{"unexpected argument", []string{"extra"}},
		{"-discover without -post", []string{"-discover"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "events.csv")
			// -out goes first: flag parsing stops at the first non-flag argument.
			args := append([]string{"-out", out}, tt.args...)

			if err := run(t.Context(), args, io.Discard); err == nil {
				t.Errorf("run(%v) error = nil, want an error", tt.args)
			}
		})
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	return b
}
