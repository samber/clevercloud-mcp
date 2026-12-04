// Command clevercloud-mcp is a remote MCP server exposing Clever Cloud.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/samber/clevercloud-mcp/internal/accounts"
	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/config"
	"github.com/samber/clevercloud-mcp/internal/crypto"
	"github.com/samber/clevercloud-mcp/internal/store"
)

const (
	cmdGenkey  = "genkey"
	cmdVersion = "version"

	// exitFailure is the conventional non-zero exit code for any error.
	exitFailure = 1
)

// allCommands lists every subcommand, for the unknown-command message.
var allCommands = []string{config.CmdServe, cmdGenkey, config.CmdRekey, config.CmdDisconnect, cmdVersion}

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

// run dispatches the subcommand and returns the process exit code. A missing
// subcommand, or one starting with "-", means serve with those flags.
func run(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	cmd := config.CmdServe
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}

	switch cmd {
	case cmdVersion:
		return runVersion(stdout)
	case cmdGenkey:
		return runGenkey(cmd, args, stdout, stderr)
	case config.CmdServe, config.CmdRekey, config.CmdDisconnect:
		return runConfigured(cmd, args, getenv, stdout, stderr)
	default:
		_, _ = fmt.Fprintf(stderr, "unknown command %q (want %s)\n", cmd, strings.Join(allCommands, ", "))

		return exitFailure
	}
}

// runVersion prints the build version.
func runVersion(stdout io.Writer) int {
	if _, err := fmt.Fprintln(stdout, appVersion()); err != nil {
		return exitFailure
	}

	return 0
}

// runGenkey prints a fresh keyring entry. It never loads config: it creates
// the key the config needs.
func runGenkey(cmd string, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		_, _ = fmt.Fprintf(stderr, "%s: unexpected arguments %q\n", cmd, args)
		return exitFailure
	}

	entry, err := crypto.GenerateKey()
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return exitFailure
	}

	if _, err := fmt.Fprintln(stdout, entry); err != nil {
		return exitFailure
	}

	return 0
}

// runConfigured loads the configuration of a command that needs one, then runs it.
func runConfigured(cmd string, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	cfg, err := config.Load(cmd, args, getenv)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			config.Usage(stdout)
			return 0
		}

		_, _ = fmt.Fprintln(stderr, err)

		return exitFailure
	}

	switch cmd {
	case config.CmdRekey:
		err = runRekey(context.Background(), cfg, stdout)
	case config.CmdDisconnect:
		err = runDisconnect(context.Background(), cfg, stdout)
	default:
		ctx, stop := signalContext(context.Background())
		err = runServe(ctx, cfg, stdout)

		stop()
	}

	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return exitFailure
	}

	return 0
}

// openStore parses the keyring and opens the database named by cfg.
func openStore(ctx context.Context, cfg config.Config) (*store.Store, error) {
	kr, err := crypto.ParseKeyring(cfg.EncryptionKeys)
	if err != nil {
		return nil, err
	}

	return store.Open(ctx, cfg.DBPath, kr)
}

// runRekey re-encrypts every stored secret under the active key.
func runRekey(ctx context.Context, cfg config.Config, stdout io.Writer) (err error) {
	st, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, st.Close()) }()

	n, err := st.Rekey(ctx)
	if err != nil {
		return err
	}

	_, err = fmt.Fprintf(stdout, "re-encrypted %d rows\n", n)

	return err
}

// runDisconnect deletes the user with the given Clever Cloud user id, with
// every row about them, and revokes their token at Clever Cloud.
func runDisconnect(ctx context.Context, cfg config.Config, stdout io.Writer) (err error) {
	st, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, st.Close()) }()

	cc := clever.New(clever.Config{
		BaseURL:   cfg.CleverAPIURL,
		Consumer:  clever.Consumer{Key: cfg.CleverConsumerKey, Secret: cfg.CleverConsumerSecret},
		UserAgent: userAgent(),
	})

	return disconnectUser(ctx, accounts.New(st, st.AuthStore(time.Now), cc, slog.Default()), cfg.Args[0], stdout)
}

// disconnectUser deletes the user whose Clever Cloud user id is who, with every
// row about them, then revokes their stored Clever Cloud token. The success
// line names the Clever Cloud id and the internal id so the operator can
// confirm which person was matched, and says what became of the token. A
// refused revoke is no failure, since the user is gone from this server; the
// line then says so, with the kind and status of the refusal and no credential,
// so the operator can remove the application in the Clever Cloud console.
func disconnectUser(ctx context.Context, svc *accounts.Service, who string, stdout io.Writer) error {
	out, err := svc.Disconnect(ctx, who)
	if err != nil {
		return fmt.Errorf("disconnect %q: %w", who, err)
	}

	_, err = fmt.Fprintf(stdout, "disconnected clever id %s (user %s)%s\n", out.User.CleverID, out.User.ID, disconnectTail(out))

	return err
}

// disconnectTail says what became of the token, at the end of the success line.
// It says "NOT revoked" for a token that could not be read as for one that
// Clever Cloud refused, so the operator never takes a left-over token for revoked.
func disconnectTail(out accounts.Outcome) string {
	switch {
	case out.TokenRevoked:
		return ", token revoked at Clever Cloud"
	case out.TokenUnreadable:
		return ", token NOT revoked at Clever Cloud (the stored token could not be read): remove the application in the Clever Cloud console"
	case out.RevokeErr != nil:
		return fmt.Sprintf(", token NOT revoked at Clever Cloud (%v): remove the application in the Clever Cloud console", out.RevokeErr)
	default:
		return ""
	}
}
