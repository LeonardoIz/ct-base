// Package ctinit is ct-init's entry point, importable so you can build ct-init with
// extra modules compiled in (see examples/module):
//
//	package main
//
//	import (
//		"github.com/LeonardoIz/ct-base/ctinit"
//		_ "example.com/my/module" // calls ctinit.RegisterCommand / RegisterHook in init()
//	)
//
//	func main() { ctinit.Main() }
package ctinit

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/LeonardoIz/ct-base/internal/config"
	"github.com/LeonardoIz/ct-base/internal/supervisor"
)

// Version is set at build time with -ldflags "-X github.com/LeonardoIz/ct-base/ctinit.Version=...".
var Version = "dev"

type command struct {
	usage string
	run   func(args []string) int
}

var commands = map[string]command{}

// RegisterCommand adds `ct-init <name> args...`. Call it from init(); names must be unique.
func RegisterCommand(name, usage string, run func(args []string) int) {
	if _, dup := commands[name]; dup || name == "" || strings.HasPrefix(name, "-") {
		panic("ct-init: bad or duplicate command " + name)
	}
	commands[name] = command{usage, run}
}

// RegisterHook runs fn in phase "init" (before services; an error aborts startup) or
// "finish" (after everything stopped; errors are only logged), before the hook files.
// As PID 1, ct-init reaps every child: commands started with os/exec cannot be waited
// for (Wait returns ECHILD), so check their effects instead of their exit status.
func RegisterHook(phase string, fn func(exitCode int) error) { supervisor.AddHook(phase, fn) }

// RegisterProbeScheme lets http probes and wait targets use name:// URLs (e.g. https),
// connecting through dial; defaultPort applies when the URL has none. Call it from init().
func RegisterProbeScheme(name, defaultPort string, dial func(addr, serverName string, timeout time.Duration) (net.Conn, error)) {
	supervisor.AddScheme(name, defaultPort, dial)
}

func usage() string {
	var b strings.Builder
	b.WriteString("usage: ct-init [--] [cmd args...]      init and supervisor (ENTRYPOINT)\n")
	names := make([]string, 0, len(commands))
	for n := range commands {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		fmt.Fprintf(&b, "       ct-init %s\n", commands[n].usage)
	}
	b.WriteString("\nServices: $CT_INIT_DIR/services.d/*.yaml (default /etc/ct-init).\n")
	b.WriteString("Docs: https://github.com/LeonardoIz/ct-base\n")
	return b.String()
}

// Main runs ct-init and exits.
func Main() {
	args := os.Args[1:]
	if len(args) > 0 {
		switch a := args[0]; {
		case a == "--":
			args = args[1:]
		case a == "-V" || a == "--version":
			fmt.Println("ct-init", Version)
			return
		case a == "-h" || a == "--help":
			fmt.Print(usage())
			return
		case commands[a].run != nil:
			os.Exit(commands[a].run(args[1:]))
		case strings.HasPrefix(a, "-"):
			fail("unknown flag %s\n%s", a, usage())
		}
	}
	os.Exit(runInit(args))
}

func runInit(args []string) int {
	if os.Getenv("CT_INIT_ACTIVE") != "" && len(args) > 0 {
		// Nested under a running ct-init (e.g. CMD ["ct-init", ...] in an image whose
		// ENTRYPOINT is already ct-init): don't start the services twice, just run cmd.
		path, err := exec.LookPath(args[0])
		if err != nil {
			fail("%v", err)
		}
		fail("%v", syscall.Exec(path, args, os.Environ()))
	}
	os.Setenv("CT_INIT_ACTIVE", "1")

	if err := supervisor.LoadFileEnv(); err != nil {
		fail("%v", err)
	}
	if err := supervisor.ApplyUserEnv(); err != nil {
		fail("%v", err)
	}
	cfg, err := loadConfig(args)
	if err != nil {
		fail("%v", err)
	}
	if len(cfg.Services) == 0 {
		fail("nothing to run: pass a command or add services to %s/services.d", cfg.Dir)
	}
	verbose := len(cfg.Services) > 1 || cfg.Services[0].Name != "main" // plain tini-style use stays silent
	return supervisor.Run(cfg, verbose)
}

// loadConfig reads $CT_INIT_DIR and adds args, if any, as the "main" service.
func loadConfig(args []string) (*config.Config, error) {
	dir := os.Getenv("CT_INIT_DIR")
	if dir == "" {
		dir = config.DefaultDir
	}
	cfg, err := config.Load(dir)
	if err == nil {
		err = supervisor.CheckSchemes(cfg)
	}
	if err != nil {
		return nil, err
	}
	if len(args) > 0 {
		m := &config.Service{Name: "main", Exec: args, Main: true, Critical: true}
		for _, s := range cfg.Services {
			m.Depends = append(m.Depends, s.Name)
		}
		cfg.Services = append(cfg.Services, m)
		if err := cfg.Validate(); err != nil {
			return nil, err
		}
	}
	return cfg, nil
}

func fail(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "ct-init: "+format+"\n", a...)
	os.Exit(1)
}
