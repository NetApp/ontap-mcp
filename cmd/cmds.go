package cmd

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/alecthomas/kong"
	"github.com/netapp/ontap-mcp/config"
	"github.com/netapp/ontap-mcp/server"
	"github.com/netapp/ontap-mcp/version"
)

var logger = setupLogger()

type Globals struct {
	LogLevel   string `enum:"debug,info,warn,error" default:"info" env:"LOG_LEVEL" help:"Log level, one of: ${enum}"`
	ConfigPath string `name:"config" default:"ontap.yaml" env:"ONTAP_MCP_CONFIG" help:"ONTAP-MCP config path"`
	ToolMode   string `enum:"legacy,multiplex,both" default:"multiplex" env:"TOOL_MODE" help:"ONTAP-MCP tool mode, one of: ${enum}. legacy and both are deprecated and will be removed in the next release, use multiplex"`
}

type CLI struct {
	Globals
	Version  kong.VersionFlag `name:"version" short:"v" help:"Print version and exit"`
	Start    StartCmd         `cmd:"" help:"Start ONTAP MCP server"`
	Generate GenerateCmd      `cmd:"" help:"Generate ONTAP MCP artifacts"`
}

type StartCmd struct {
	Host            string        `default:"localhost" help:"Listening address"`
	Port            int           `default:"8080" help:"Listening port" env:"ONTAP_MCP_PORT"`
	InspectTraffic  bool          `default:"false" help:"Inspect MCP HTTP traffic"`
	ReadOnly        bool          `default:"false" help:"Run MCP in read-only mode. This disables all tool calls that modify ONTAP state."`
	Stateless       bool          `default:"true" help:"Keep no per-client MCP sessions (default); required behind proxies or gateways that don't preserve session headers, e.g. on-premises data gateways. Pass --stateless=false for stateful sessions."`
	JSONResponse    bool          `default:"false" help:"Respond with application/json instead of text/event-stream. Required when deploying behind proxies or gateways that do not relay SSE/chunked responses, e.g. on-premises data gateways."`
	SessionTimeout  time.Duration `default:"24h" help:"Close MCP sessions that receive no requests for this long. 0 disables the timeout. Requires --stateless=false."`
	ListDeadline    time.Duration `default:"20s" help:"Time limit for list_registered_clusters."`
	ListConcurrency int           `default:"50" help:"Clusters list_registered_clusters checks at once. Each check can run a credentials script, so lower it if those scripts call a rate-limited service."`
}

// Validate is called by kong after parsing.
func (a *StartCmd) Validate(kctx *kong.Context) error {
	if a.SessionTimeout < 0 {
		return fmt.Errorf("--session-timeout must be 0 (disabled) or positive, got %s", a.SessionTimeout)
	}
	if a.Stateless && hasFlag(kctx, "session-timeout") {
		return errors.New("--session-timeout requires --stateless=false")
	}
	if a.ListDeadline <= 0 {
		return fmt.Errorf("--list-deadline must be positive, got %s", a.ListDeadline)
	}
	if a.ListConcurrency <= 0 {
		return fmt.Errorf("--list-concurrency must be positive, got %d", a.ListConcurrency)
	}
	return nil
}

func hasFlag(kctx *kong.Context, name string) bool {
	return kctx != nil && slices.ContainsFunc(kctx.Path, func(p *kong.Path) bool {
		return p.Flag != nil && p.Flag.Name == name
	})
}

func (a *StartCmd) serverOptions(toolMode string) server.Options {
	return server.Options{
		Host:            a.Host,
		Port:            a.Port,
		InspectTraffic:  a.InspectTraffic,
		ReadOnly:        a.ReadOnly,
		Stateless:       a.Stateless,
		JSONResponse:    a.JSONResponse,
		SessionTimeout:  a.SessionTimeout,
		ToolMode:        toolMode,
		ListDeadline:    a.ListDeadline,
		ListConcurrency: a.ListConcurrency,
	}
}

func (a *StartCmd) Run(cli *CLI) error {
	abs, err := filepath.Abs(cli.ConfigPath)
	if err != nil {
		return fmt.Errorf("failed to Abs config path=%s err=%w", cli.ConfigPath, err)
	}
	logger.Info("Reading config", slog.String("path", abs))
	cfg, err := config.ReadConfig(cli.ConfigPath)
	if err != nil {
		return fmt.Errorf("failed to read config path=%s err=%w", cli.ConfigPath, err)
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Skipped)) {
		logger.Info("skipping poller", slog.String("poller", name), slog.String("reason", cfg.Skipped[name]))
	}
	if len(cfg.Pollers) == 0 && len(cfg.Skipped) > 0 {
		logger.Warn("no ONTAP pollers left after filtering config", slog.String("path", abs))
	}
	logger.Debug("tool mode", slog.String("tool_mode", cli.ToolMode))
	if cli.ToolMode != "multiplex" {
		logger.Warn("tool-mode values legacy and both are deprecated and will be removed in the next release; use multiplex", slog.String("tool_mode", cli.ToolMode))
	}

	app, err := server.NewApp(cfg, a.serverOptions(cli.ToolMode), logger)
	if err != nil {
		return err
	}
	app.StartServer()
	return nil
}

func Parse() {
	aCli := &CLI{}
	ctx := kong.Parse(aCli,
		kong.Name("ontap-mcp"),
		kong.Description("NetApp ONTAP MCP server"),
		kong.UsageOnError(),
		kong.ConfigureHelp(kong.HelpOptions{
			Compact: true,
		}),
		kong.Vars{"version": version.String()},
	)
	err := ctx.Run(aCli)
	ctx.FatalIfErrorf(err)
}

func setupLogger() *slog.Logger {
	level := slog.LevelInfo // default level

	if envLevel := os.Getenv("LOG_LEVEL"); envLevel != "" {
		switch strings.ToUpper(envLevel) {
		case "DEBUG":
			level = slog.LevelDebug
		case "INFO":
			level = slog.LevelInfo
		case "WARN":
			level = slog.LevelWarn
		case "ERROR":
			level = slog.LevelError
		}
	}

	handler := slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
		Level:     level,
		AddSource: true,
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.SourceKey {
				source := a.Value.Any().(*slog.Source)
				source.File = filepath.Base(source.File)
			}
			return a
		},
	})

	l := slog.New(handler)
	// Make LOG_LEVEL apply to slog's top-level functions too.
	slog.SetDefault(l)
	return l
}
