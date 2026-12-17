package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/AbrahamCete/rtve-cli/internal/cli"
	"github.com/AbrahamCete/rtve-cli/internal/mcp"
	"github.com/AbrahamCete/rtve-cli/internal/rtve"
)

var version = ""

func resolveVersion() string {
	if v := strings.TrimSpace(version); v != "" {
		return v
	}
	if bi, ok := debug.ReadBuildInfo(); ok {
		if v := strings.TrimSpace(bi.Main.Version); v != "" && v != "(devel)" {
			return v
		}
		var rev, ts string
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				rev = s.Value
			case "vcs.time":
				ts = s.Value
			}
		}
		if len(rev) >= 12 {
			if parsed, err := time.Parse(time.RFC3339, ts); err == nil {
				return fmt.Sprintf("v0.0.0-%s-%s", parsed.UTC().Format("20060102150405"), rev[:12])
			}
			return rev[:12]
		}
	}
	return "dev"
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var opts []rtve.ClientOption
	if envURL := strings.TrimSpace(os.Getenv("RTVE_BASE_URL")); envURL != "" {
		validated, err := rtve.ValidateLoopbackBaseURL(envURL)
		if err != nil {
			os.Exit(cli.WriteError(os.Stderr, cli.EffectiveHumanFlag(os.Args[1:]), err))
		}
		opts = append(opts, rtve.WithBaseURL(validated))
	}

	ver := resolveVersion()
	app := &cli.App{
		Version: ver,
		Client:  rtve.NewClient(opts...),
		Stdin:   os.Stdin,
		Stdout:  os.Stdout,
		Stderr:  os.Stderr,
		RunMCP: func(ctx context.Context, c *rtve.Client, in io.Reader, out io.Writer) error {
			return mcp.ServeStdio(ctx, c, ver, in, out)
		},
	}
	os.Exit(app.Run(ctx, os.Args[1:]))
}
