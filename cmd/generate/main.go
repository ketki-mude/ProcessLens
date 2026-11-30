// Command generate writes a synthetic invoice-approval event log as CSV,
// plus a ground_truth.json that describes the rules built into it.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/ketki-mude/processlens/internal/eventlog"
	"github.com/ketki-mude/processlens/internal/generator"
)

func main() {
	if err := run(os.Args[1:], os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "generate: %v\n", err)
		os.Exit(1)
	}
}

// run parses args, generates the log and writes both files. It uses its own
// FlagSet instead of the global flag functions, so it can be tested.
func run(args []string, stderr io.Writer) error {
	defaults := generator.DefaultConfig()

	fs := flag.NewFlagSet("generate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cases := fs.Int("cases", defaults.Cases, "number of invoices (cases) to generate")
	seed := fs.Uint64("seed", defaults.Seed, "random seed; the same seed gives identical output")
	start := fs.String("start", defaults.Start.Format(time.DateOnly), "first arrival date, YYYY-MM-DD (UTC)")
	out := fs.String("out", "data/events.csv", "path of the CSV event log to write")
	truthPath := fs.String("truth", "", "path of the ground truth JSON (default: ground_truth.json next to -out)")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return fmt.Errorf("parsing flags: %w", err)
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments: %v", fs.Args())
	}

	startDate, err := time.Parse(time.DateOnly, *start)
	if err != nil {
		return fmt.Errorf("parsing -start: %w", err)
	}
	if *truthPath == "" {
		*truthPath = filepath.Join(filepath.Dir(*out), "ground_truth.json")
	}

	cfg := defaults
	cfg.Cases = *cases
	cfg.Seed = *seed
	cfg.Start = startDate

	res, err := generator.Generate(cfg)
	if err != nil {
		return fmt.Errorf("generating event log: %w", err)
	}

	err = writeFile(*out, func(w io.Writer) error {
		return eventlog.WriteCSV(w, generator.AttributeKeys(), res.Events)
	})
	if err != nil {
		return err
	}

	err = writeFile(*truthPath, func(w io.Writer) error {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(res.Truth)
	})
	if err != nil {
		return err
	}

	logger := slog.New(slog.NewTextHandler(stderr, nil))
	logger.Info("wrote event log",
		"cases", res.Truth.Cases, "events", res.Truth.Events, "seed", cfg.Seed,
		"csv", *out, "truth", *truthPath)
	return nil
}

// writeFile creates path (and its directory), hands write a buffered writer,
// and returns every error, including one from closing the file.
func writeFile(path string, write func(w io.Writer) error) (err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("creating directory for %s: %w", path, err)
	}

	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("creating %s: %w", path, err)
	}
	// Close can report a failed final write. The named return value err
	// lets this deferred function return that error if nothing failed earlier.
	defer func() {
		if closeErr := f.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("closing %s: %w", path, closeErr)
		}
	}()

	buf := bufio.NewWriter(f)
	if err := write(buf); err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}
	if err := buf.Flush(); err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}
	return nil
}
