// Command gpt-load-mcp is a standalone MCP server for the GPT Load control API.
//
// Transports: stdio only. stdout carries the MCP protocol; every diagnostic
// line goes to stderr.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/torch817/mcp-gpt-load/internal/artifacts"
	"github.com/torch817/mcp-gpt-load/internal/compat"
	"github.com/torch817/mcp-gpt-load/internal/config"
	"github.com/torch817/mcp-gpt-load/internal/contracts"
	"github.com/torch817/mcp-gpt-load/internal/instances"
	"github.com/torch817/mcp-gpt-load/internal/journal"
	"github.com/torch817/mcp-gpt-load/internal/policy"
	"github.com/torch817/mcp-gpt-load/internal/tools"
)

// Version is the server version; overridden with -ldflags "-X main.Version=…".
var Version = "0.1.0"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "gpt-load-mcp:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	command := "serve"
	if len(args) > 0 && args[0] != "" && args[0][0] != '-' {
		command = args[0]
		args = args[1:]
	}
	switch command {
	case "serve":
		return serve(args)
	case "version":
		fmt.Printf("gpt-load-mcp %s (verified GPT Load release %s; supported releases: %s)\n",
			Version, compat.Release, strings.Join(compat.SupportedVersionsWithoutPrefix(), ", "))
		return nil
	case "doctor":
		return doctor(args)
	case "catalog":
		return catalog()
	case "artifact":
		return artifactCommand(args)
	case "approve":
		return approveCommand(args)
	case "plans":
		return plansCommand(args)
	case "help", "-h", "--help":
		usage()
		return nil
	default:
		usage()
		return fmt.Errorf("unknown command %q", command)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `gpt-load-mcp — standalone stdio MCP server for GPT Load

Usage:
  gpt-load-mcp serve [--config FILE]     run the MCP server on stdio (default)
  gpt-load-mcp version                   print versions
  gpt-load-mcp doctor [--config FILE]    local diagnostics, no restart/discovery
  gpt-load-mcp catalog                   print the route/tool coverage table
  gpt-load-mcp artifact list [--config FILE]
  gpt-load-mcp artifact get <id> [--config FILE]     print a payload (operator only)
  gpt-load-mcp artifact delete <id> [--config FILE]
  gpt-load-mcp approve <plan-id> [--config FILE]     record operator approval
  gpt-load-mcp plans [--config FILE]

Environment:
  GPTLOAD_MCP_CONFIG         config path
  GPTLOAD_MCP_ROLE           observer|operator|admin|secret-operator
  GPTLOAD_MCP_STATE_DIR      journal/plan directory
  GPTLOAD_MCP_ARTIFACT_ROOT  artifact root
`)
}

func parseConfigFlag(args []string) (string, []string, error) {
	var configPath string
	var rest []string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--config", "-c":
			if i+1 >= len(args) {
				return "", nil, errors.New("--config requires a path")
			}
			configPath = args[i+1]
			i++
		default:
			rest = append(rest, args[i])
		}
	}
	return configPath, rest, nil
}

type runtime struct {
	cfg       config.Config
	instances *instances.Manager
	policy    *policy.Policy
	artifacts *artifacts.Store
	journal   *journal.Journal
}

func build(configPath string) (*runtime, error) {
	cfg, err := config.Load(configPath)
	if err != nil {
		return nil, err
	}
	inst, err := instances.New(cfg)
	if err != nil {
		return nil, err
	}
	pol, err := policy.New(cfg.Policy)
	if err != nil {
		return nil, err
	}
	rt := &runtime{cfg: cfg, instances: inst, policy: pol}
	if cfg.Artifacts.Root != "" {
		store, err := artifacts.New(artifacts.Options{
			Root:     cfg.Artifacts.Root,
			TTL:      timeHours(cfg.Artifacts.TTLHours),
			MaxBytes: cfg.Artifacts.MaxBytes,
		})
		if err != nil {
			return nil, fmt.Errorf("artifact store: %w", err)
		}
		rt.artifacts = store
	}
	if cfg.StateDir != "" {
		j, err := journal.OpenWithOptions(journal.Options{
			Dir:               cfg.StateDir,
			MaxPlans:          cfg.Journal.MaxPlans,
			MaxPlanBytes:      cfg.Journal.MaxPlanBytes,
			MaxJournalBytes:   cfg.Journal.MaxJournalBytes,
			EvidenceRetention: timeHours(cfg.Journal.EvidenceRetentionHours),
		})
		if err != nil {
			return nil, fmt.Errorf("journal: %w", err)
		}
		rt.journal = j
	}
	return rt, nil
}

func serve(args []string) error {
	configPath, rest, err := parseConfigFlag(args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return fmt.Errorf("serve: unexpected arguments %v", rest)
	}
	rt, err := build(configPath)
	if err != nil {
		return err
	}
	api := tools.New(tools.Options{
		Config: rt.cfg, Instances: rt.instances, Policy: rt.policy,
		Artifacts: rt.artifacts, Journal: rt.journal, Version: Version,
	})
	server := mcp.NewServer(&mcp.Implementation{Name: rt.cfg.ServerName, Version: Version}, &mcp.ServerOptions{
		Instructions: "GPT Load control-plane MCP server. Reads are safe; mutations require the operator role, " +
			"a verified upstream version (" + compat.Release + ") and, for change sets, an operator approval recorded on this host. " +
			"Secrets are never returned to the model: they go to owner-only artifacts readable with the local CLI.",
	})
	names := tools.Register(server, api)
	if err := tools.RegisterResources(server, api); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "gpt-load-mcp %s: %d tools, release %s, %d instance(s), role %s, stdio transport\n",
		Version, len(names), compat.Release, len(rt.cfg.Instances), rt.policy.Role())
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err = server.Run(ctx, &mcp.StdioTransport{})
	if err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

func doctor(args []string) error {
	configPath, rest, err := parseConfigFlag(args)
	if err != nil {
		return err
	}
	if len(rest) > 1 {
		return errors.New("doctor: at most one instance id may be given")
	}
	instanceID := ""
	if len(rest) == 1 {
		instanceID = rest[0]
	}
	rt, err := build(configPath)
	if err != nil {
		return err
	}
	api := tools.New(tools.Options{
		Config: rt.cfg, Instances: rt.instances, Policy: rt.policy,
		Artifacts: rt.artifacts, Journal: rt.journal, Version: Version,
	})
	out, err := api.RunDoctor(context.Background(), instanceID)
	if err != nil {
		return err
	}
	status := "ok"
	fail := 0
	for _, c := range out.Checks {
		fmt.Printf("%-34s %-5s %s\n", c.Name, c.Status, c.Detail)
		if c.Status == "fail" {
			status = "fail"
			fail++
		}
	}
	fmt.Printf("verdict: %s (%d failed checks)\n", status, fail)
	if fail > 0 {
		return errors.New("doctor found failed checks")
	}
	return nil
}

func catalog() error {
	problems := contracts.Validate()
	bindings := contracts.All()
	fmt.Printf("gpt-load-mcp: verified GPT Load release %s, %d registered routes\n\n", compat.Release, len(bindings))
	fmt.Printf("%-46s %-6s %-58s %s\n", "ROUTE", "METHOD", "PATH", "TOOLS")
	for _, b := range bindings {
		toolList := "internal-only: " + b.Internal
		if len(b.Tools) > 0 {
			toolList = join(b.Tools, ", ")
		}
		fmt.Printf("%-46s %-6s %-58s %s\n", b.Operation, b.Method, b.Path, toolList)
	}
	fmt.Printf("\n%d tool names promised by the registry\n", len(contracts.Tools()))
	if len(problems) > 0 {
		fmt.Println("\ncoverage problems:")
		for _, p := range problems {
			fmt.Println(" -", p)
		}
		return errors.New("coverage problems found")
	}
	fmt.Println("coverage: every registered route is bound to a tool or has an explicit internal-only reason")
	return nil
}

func join(items []string, sep string) string {
	out := ""
	for i, item := range items {
		if i > 0 {
			out += sep
		}
		out += item
	}
	return out
}

func artifactCommand(args []string) error {
	configPath, rest, err := parseConfigFlag(args)
	if err != nil {
		return err
	}
	if len(rest) == 0 {
		return errors.New("artifact: expected list|get|delete")
	}
	rt, err := build(configPath)
	if err != nil {
		return err
	}
	if rt.artifacts == nil {
		return errors.New("artifact: no artifact root configured")
	}
	switch rest[0] {
	case "list":
		items, err := rt.artifacts.List()
		if err != nil {
			return err
		}
		for _, m := range items {
			fmt.Printf("%s\t%s\t%d bytes\t%s\t%s\n", m.ID, m.Kind, m.Bytes, m.CreatedAt.UTC().Format("2006-01-02T15:04:05Z"), m.Note)
		}
		return nil
	case "get":
		if len(rest) < 2 {
			return errors.New("artifact get: id required")
		}
		meta, payload, err := rt.artifacts.Get(rest[1])
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "artifact %s kind=%s bytes=%d sha256=%s\n", meta.ID, meta.Kind, meta.Bytes, meta.SHA256)
		os.Stdout.Write(payload)
		if len(payload) == 0 || payload[len(payload)-1] != '\n' {
			fmt.Println()
		}
		return nil
	case "delete":
		if len(rest) < 2 {
			return errors.New("artifact delete: id required")
		}
		if err := rt.artifacts.Delete(rest[1]); err != nil {
			return err
		}
		fmt.Println("deleted", rest[1])
		return nil
	default:
		return fmt.Errorf("artifact: unknown subcommand %q", rest[0])
	}
}

func approveCommand(args []string) error {
	configPath, rest, err := parseConfigFlag(args)
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return errors.New("approve: exactly one plan id is required")
	}
	rt, err := build(configPath)
	if err != nil {
		return err
	}
	if rt.journal == nil {
		return errors.New("approve: no journal configured")
	}
	plan, err := rt.journal.LoadPlan(rest[0])
	if err != nil {
		return err
	}
	actor := os.Getenv("USER")
	if actor == "" {
		actor = "operator"
	}
	host, _ := os.Hostname()
	plan.Approval = &journal.Approval{At: timeNow(), Actor: actor + "@" + host, Method: "local-cli"}
	if err := rt.journal.SavePlan(plan); err != nil {
		return err
	}
	if err := rt.journal.Append(journal.Entry{PlanID: plan.ID, StepIndex: -1, Operation: "plan.approve", Status: journal.StatusApproved, Detail: plan.Approval.Actor}); err != nil {
		return err
	}
	fmt.Printf("approved plan %s (%d steps, reversible=%t, risk=%s) by %s\n", plan.ID, len(plan.Steps), plan.Reversible, plan.Risk, plan.Approval.Actor)
	return nil
}

func plansCommand(args []string) error {
	configPath, _, err := parseConfigFlag(args)
	if err != nil {
		return err
	}
	rt, err := build(configPath)
	if err != nil {
		return err
	}
	if rt.journal == nil {
		return errors.New("plans: no journal configured")
	}
	plans, err := rt.journal.ListPlans(100)
	sort.Slice(plans, func(i, j int) bool { return plans[i].CreatedAt.After(plans[j].CreatedAt) })
	for _, p := range plans {
		approval := "pending"
		if p.Approval != nil {
			approval = "approved"
		}
		fmt.Printf("%s\t%s\t%d steps\treversible=%t\t%s\t%s\n", p.ID, p.Instance, len(p.Steps), p.Reversible, approval, p.Summary)
	}
	if err != nil {
		// Refused files (corrupt or legacy credential-bearing) are reported
		// after the readable plans, never silently skipped.
		return err
	}
	return nil
}

var timeNow = func() time.Time { return time.Now().UTC() }

func timeHours(h int) time.Duration {
	if h <= 0 {
		h = 24
	}
	return time.Duration(h) * time.Hour
}
