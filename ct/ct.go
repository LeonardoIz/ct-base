// Package ct is ct's entry point, importable so you can build ct with
// extra modules compiled in (see examples/module):
//
//	package main
//
//	import (
//		"github.com/LeonardoIz/ct-base/ct"
//		_ "example.com/my/module" // calls ct.RegisterCommand / RegisterHook in init()
//	)
//
//	func main() { ct.Main() }
package ct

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

// Version is set at build time with -ldflags "-X github.com/LeonardoIz/ct-base/ct.Version=...".
var Version = "dev"

type command struct {
	usage string
	run   func(args []string) int
}

var commands = map[string]command{}

// RegisterCommand adds `ct <name> args...`. Call it from init(); names must be unique.
func RegisterCommand(name, usage string, run func(args []string) int) {
	if _, dup := commands[name]; dup || name == "" || strings.HasPrefix(name, "-") {
		panic("ct: bad or duplicate command " + name)
	}
	commands[name] = command{usage, run}
}

// RegisterHook runs fn in phase "init" (before services; an error aborts startup) or
// "finish" (after everything stopped; errors are only logged), before the hook files.
// As PID 1, ct reaps every child: commands started with os/exec cannot be waited
// for (Wait returns ECHILD), so check their effects instead of their exit status.
func RegisterHook(phase string, fn func(exitCode int) error) { supervisor.AddHook(phase, fn) }

// RegisterProbeScheme lets http probes and wait targets use name:// URLs (e.g. https),
// connecting through dial; defaultPort applies when the URL has none. Call it from init().
func RegisterProbeScheme(name, defaultPort string, dial func(addr, serverName string, timeout time.Duration) (net.Conn, error)) {
	supervisor.AddScheme(name, defaultPort, dial)
}

func usage() string {
	var b strings.Builder
	b.WriteString("usage: ct [--] [cmd args...]      init and supervisor (ENTRYPOINT)\n")
	names := make([]string, 0, len(commands))
	for n := range commands {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		fmt.Fprintf(&b, "       ct %s\n", commands[n].usage)
	}
	b.WriteString("\nServices: $CT_DIR/services.d/*.yaml (default /etc/ct).\n")
	b.WriteString("Docs: https://github.com/LeonardoIz/ct-base\n")
	return b.String()
}

// Main runs ct and exits.
func Main() {
	args := os.Args[1:]
	if len(args) > 0 {
		switch a := args[0]; {
		case a == "--":
			args = args[1:]
		case a == "-V" || a == "--version":
			fmt.Println("ct", Version)
			return
		case a == "-h" || a == "--help":
			fmt.Print(usage())
			return
		case commands[a].run != nil:
			os.Exit(commands[a].run(args[1:]))
		case a == "version" && len(args) == 1:
			fmt.Println("ct", Version)
			return
		case strings.HasPrefix(a, "-"):
			fail("unknown flag %s\n%s", a, usage())
		}
	}
	os.Exit(runInit(args))
}

func runInit(args []string) int {
	if os.Getenv("CT_ACTIVE") != "" && len(args) > 0 {
		// Nested under a running ct (e.g. CMD ["ct", ...] in an image whose
		// ENTRYPOINT is already ct): don't start the services twice, just run cmd.
		path, err := exec.LookPath(args[0])
		if err != nil {
			fail("%v", err)
		}
		fail("%v", syscall.Exec(path, args, os.Environ()))
	}
	if os.Getpid() != 1 && supervisor.Running() {
		// e.g. `docker exec app ct typo`: a second ct would start every service again and take
		// over the control socket. PID 1 is always the container's own ct.
		what := ""
		if len(args) > 0 {
			what = fmt.Sprintf(" and %q is not one of its commands", args[0])
		}
		fail("ct is already running here%s; see ct --help (a separate ct needs its own CT_SOCKET)", what)
	}
	os.Setenv("CT_ACTIVE", "1")

	if err := supervisor.LoadFileEnv(); err != nil {
		fail("%v", err)
	}
	if err := supervisor.ApplyUserEnv(); err != nil {
		fail("%v", err)
	}
	cfg, err := loadConfig(args, loadStrict)
	if err != nil {
		fail("%v", err)
	}
	if len(cfg.Services) == 0 {
		fail("nothing to run: pass a command or add services to %s/services.d", cfg.Dir)
	}
	verbose := len(cfg.Services) > 1 || cfg.Services[0].Name != "main" // plain tini-style use stays silent
	return supervisor.Run(cfg, verbose)
}

// loadStrict also requires the secrets that services list; `ct check` does not, since an
// image build has none.
func loadStrict(dir string) (*config.Config, error) {
	cfg, err := config.Load(dir)
	if err == nil {
		err = supervisor.CheckSecrets(cfg)
	}
	return cfg, err
}

// loadConfig reads $CT_DIR and adds args, if any, as the "main" service.
func loadConfig(args []string, load func(dir string) (*config.Config, error)) (*config.Config, error) {
	dir := os.Getenv("CT_DIR")
	if dir == "" {
		dir = config.DefaultDir
	}
	cfg, err := load(dir)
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
	fmt.Fprintf(os.Stderr, "ct: "+format+"\n", a...)
	os.Exit(1)
}
