// Package secret provides values, such as API keys and tokens, that are
// fetched each time they are used: a literal, or a command that prints one.
package secret

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
)

// Source yields a secret each time it is called. A nil Source means no
// secret is configured; Get returns "" for it.
type Source func(context.Context) (string, error)

// Get calls s, or returns "" when s is nil.
func (s Source) Get(ctx context.Context) (string, error) {
	if s == nil {
		return "", nil
	}
	return s(ctx)
}

// Static is a Source that always yields value. An empty value gives a
// nil Source: no secret.
func Static(value string) Source {
	if value == "" {
		return nil
	}
	return func(context.Context) (string, error) { return value, nil }
}

// Command is a Source that runs argv, without a shell, every time it is
// called; the first line of its stdout, trimmed, is the secret. A helper
// handing out short-lived tokens does its own caching. The command runs
// Quiet.
func Command(argv []string) Source {
	return Quiet(func(ctx context.Context, stdin io.Reader, stderr io.Writer) (string, error) {
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		var stdout bytes.Buffer
		cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, &stdout, stderr
		if err := cmd.Run(); err != nil {
			return "", fmt.Errorf("command %q: %w", strings.Join(argv, " "), err)
		}
		line, _, _ := strings.Cut(stdout.String(), "\n")
		value := strings.TrimSpace(line)
		if value == "" {
			return "", fmt.Errorf("command %q printed nothing on its first line", strings.Join(argv, " "))
		}
		return value, nil
	})
}

// Quiet is a Source from a fetch that runs a command with the given
// stdin and stderr. The command gets no stdin, and its stderr goes into
// the error when the fetch fails, so it never writes into ofc's terminal.
func Quiet(fetch func(ctx context.Context, stdin io.Reader, stderr io.Writer) (string, error)) Source {
	return func(ctx context.Context) (string, error) {
		var stderr bytes.Buffer
		value, err := fetch(ctx, nil, &stderr)
		if err != nil {
			if msg := strings.TrimSpace(stderr.String()); msg != "" {
				return "", fmt.Errorf("%w: %s", err, msg)
			}
			return "", err
		}
		return value, nil
	}
}

// ShellCommand is Command for a command line run by `sh -c`, for settings
// that are a single string (a flag or an environment variable).
func ShellCommand(line string) Source {
	return Command([]string{"sh", "-c", line})
}
