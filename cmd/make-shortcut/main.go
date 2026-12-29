// Command make-shortcut writes the unsigned Shortcut, which `shortcuts sign
// --mode anyone` then signs on a Mac.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/rossetv/health-mcp/internal/shortcut"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "make-shortcut:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	flags := flag.NewFlagSet("make-shortcut", flag.ContinueOnError)
	out := flags.String("o", "", "the file to write, such as health.shortcut")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *out == "" {
		return errors.New("-o is missing")
	}
	return os.WriteFile(*out, shortcut.File(), 0o644)
}
