package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

// interactive reports whether a person is at both ends: fab may then ask back.
func interactive(streams IO, opts Options) bool {
	return !opts.JSON && isTerminal(streams.Stdin) && isTerminal(streams.Stderr)
}

func isTerminal(v any) bool {
	f, ok := v.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	null, err := os.Stat(os.DevNull) // a character device too
	return err == nil && !os.SameFile(info, null)
}

// readLine reads one line from a terminal, or gives up when ctx ends.
func readLine(ctx context.Context, r io.Reader) (string, error) {
	type result struct {
		line string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		// A terminal hands over one line for each read.
		buf := make([]byte, 4096)
		n, err := r.Read(buf)
		done <- result{strings.TrimSpace(string(buf[:n])), err}
	}()
	select {
	case res := <-done:
		return res.line, res.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// askOnline asks whether this one run may use the network. Only a person at a
// terminal is asked, and only a yes counts: a script, an agent and --json get
// the refusal they always got. --airgap-strict is an answer already.
func askOnline(ctx context.Context, streams IO, opts Options, what string) bool {
	return interactive(streams, opts) && !opts.AirgapStrict && confirm(ctx, streams, what+" Go online for this run?")
}

// confirm asks a question that Enter answers with no.
func confirm(ctx context.Context, streams IO, question string) bool {
	fmt.Fprintf(streams.Stderr, "%s [y/N] ", question)
	line, err := readLine(ctx, streams.Stdin)
	if err != nil {
		fmt.Fprintln(streams.Stderr)
		return false
	}
	switch strings.ToLower(line) {
	case "y", "yes", "s", "si", "sì":
		return true
	}
	return false
}

// choose asks for a number between 1 and n. It returns 0 when the person does
// not want any.
func choose(ctx context.Context, streams IO, n int) int {
	fmt.Fprintf(streams.Stderr, "\nWhich one? 1-%d, or Enter for none: ", n)
	line, err := readLine(ctx, streams.Stdin)
	if err != nil {
		fmt.Fprintln(streams.Stderr)
		return 0
	}
	if i, err := strconv.Atoi(line); err == nil && i >= 1 && i <= n {
		return i
	}
	return 0
}
