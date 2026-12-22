package ct

import (
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/LeonardoIz/ct-base/internal/config"
	"github.com/LeonardoIz/ct-base/internal/priv"
	"github.com/LeonardoIz/ct-base/internal/supervisor"
	"github.com/LeonardoIz/ct-base/internal/tmpl"
)

func init() {
	RegisterCommand("health", "health                         exit 0 if every service is healthy", func([]string) int {
		return supervisor.Ctl("health", os.Stdout)
	})
	RegisterCommand("ctl", "ctl status [--json] | logs <svc> [n] | reload | start|stop|restart <svc> | signal <svc> <SIG>", func(args []string) int {
		return supervisor.Ctl(strings.Join(args, " "), os.Stdout)
	})
	RegisterCommand("check", "check [cmd args...]            validate the config (e.g. in a Dockerfile RUN)", check)
	RegisterCommand("wait", "wait [-t 30s] TARGET...        wait for tcp:host:port, http(s)://..., file:/path", wait)
	RegisterCommand("tmpl", "tmpl [IN [OUT]]                expand ${VAR} templates (- is stdin/stdout)", template)
	RegisterCommand("run", "run <svc> [--] cmd args         run cmd with a service's user, env, dir and limits", runAs)
	RegisterCommand("setpriv", "setpriv [flags] -- cmd args    drop privileges and exec (see -h)", setpriv)
}

func check(args []string) int {
	cfg, err := loadConfig(args, config.LoadForCheck)
	if err == nil {
		err = supervisor.CheckHooks(cfg.Dir)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "ct check: %v\n", err)
		return 1
	}
	if cfg.Unresolved != nil {
		fmt.Fprintf(os.Stderr, "ct check: warning: values not checked: %v\n", cfg.Unresolved)
	}
	bad := 0
	for _, s := range cfg.Services {
		if s.Unresolved != nil {
			fmt.Fprintf(os.Stderr, "ct check: warning: service %q not checked: %v\n", s.Name, s.Unresolved)
			continue
		}
		if err := supervisor.CheckService(s); err != nil {
			fmt.Fprintf(os.Stderr, "ct check: service %q: %v\n", s.Name, err)
			bad++
		}
	}
	if bad > 0 {
		return 1
	}
	fmt.Printf("ok: %d services in %s\n", len(cfg.Services), cfg.Dir)
	return 0
}

func wait(args []string) int {
	fs := flag.NewFlagSet("wait", flag.ContinueOnError)
	timeout := fs.Duration("t", 30*time.Second, "give up after this long")
	if fs.Parse(args) != nil || fs.NArg() == 0 {
		fmt.Fprintln(os.Stderr, "usage: ct wait [-t 30s] tcp:host:port | http://... | file:/path ...")
		return 2
	}
	var probes []*config.Probe
	for _, t := range fs.Args() {
		p, err := config.ParseTarget(t)
		if err == nil && p.HTTP != "" {
			err = supervisor.CheckURL(p.HTTP)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "ct wait: %v\n", err)
			return 2
		}
		probes = append(probes, p)
	}
	deadline := time.Now().Add(*timeout)
	for i, p := range probes {
		for !supervisor.Check(p) {
			if time.Now().After(deadline) {
				fmt.Fprintf(os.Stderr, "ct wait: timed out after %v waiting for %s\n", *timeout, fs.Arg(i))
				return 1
			}
			time.Sleep(250 * time.Millisecond)
		}
	}
	return 0
}

func template(args []string) int {
	if len(args) > 2 {
		fmt.Fprintln(os.Stderr, "usage: ct tmpl [IN [OUT]]")
		return 2
	}
	in, out := "-", "-"
	if len(args) > 0 {
		in = args[0]
	}
	if len(args) > 1 {
		out = args[1]
	}
	var src []byte
	var err error
	if in == "-" {
		src, err = io.ReadAll(os.Stdin)
	} else {
		src, err = os.ReadFile(in)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "ct tmpl: %v\n", err)
		return 1
	}
	res, err := tmpl.Expand(string(src), os.LookupEnv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ct tmpl: %s: %v\n", in, err)
		return 1
	}
	if out == "-" {
		_, err = io.WriteString(os.Stdout, res)
	} else {
		err = os.WriteFile(out, []byte(res), 0o644)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "ct tmpl: %v\n", err)
		return 1
	}
	return 0
}

// runAs execs a command the way service svc runs: its user, environment, working
// directory, caps, no_new_privs and rlimits. Meant for `docker exec`.
func runAs(args []string) int {
	if len(args) > 1 && args[1] == "--" {
		args = append(args[:1:1], args[2:]...)
	}
	if len(args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: ct run <service> [--] cmd args")
		return 2
	}
	name, cmd := args[0], args[1:]
	fail := func(code int, err error) int {
		fmt.Fprintf(os.Stderr, "ct run: %v\n", err)
		return code
	}
	// docker exec starts from the image env, so apply what ct applied at boot.
	if err := supervisor.LoadFileEnv(); err != nil {
		return fail(1, err)
	}
	if err := supervisor.ApplyUmask(); err != nil {
		return fail(1, err)
	}
	cfg, err := loadConfig(nil, loadStrict)
	if err != nil {
		return fail(1, err)
	}
	var s *config.Service
	for _, c := range cfg.Services {
		if c.Name == name {
			s = c
		}
	}
	if s == nil {
		return fail(2, fmt.Errorf("unknown service %q", name))
	}
	path, env, err := supervisor.ServiceCommand(s, cmd)
	if err != nil {
		return fail(127, err)
	}
	if s.Dir != "" {
		if err := os.Chdir(s.Dir); err != nil {
			return fail(1, err)
		}
	}
	spec := priv.Spec{User: s.User, NoNewPrivs: s.NoNewPrivs, Rlimits: s.Rlimits}
	if s.Caps != nil {
		spec.Caps = *s.Caps
	}
	return fail(126, priv.Exec(spec, path, cmd, env))
}

func setpriv(args []string) int {
	fs := flag.NewFlagSet("setpriv", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: ct setpriv [--user U[:G]] [--caps CAP,...] [--no-new-privs] [--rlimit NAME=SOFT[:HARD]]... -- cmd args")
		fs.PrintDefaults()
	}
	var spec priv.Spec
	fs.StringVar(&spec.User, "user", "", "switch to this user (name, uid, name:group or uid:gid)")
	fs.Func("caps", "keep only these capabilities (comma separated; empty drops all)", func(v string) error {
		spec.Caps = []string{}
		for _, c := range strings.Split(v, ",") {
			if c = strings.TrimSpace(c); c != "" {
				spec.Caps = append(spec.Caps, c)
			}
		}
		_, err := priv.ParseCaps(spec.Caps)
		return err
	})
	fs.BoolVar(&spec.NoNewPrivs, "no-new-privs", false, "set no_new_privs (setuid binaries stop working)")
	fs.Func("rlimit", "resource limit NAME=SOFT[:HARD] (nofile, nproc, core, ...); repeatable", func(v string) error {
		k, val, ok := strings.Cut(v, "=")
		if _, _, err := priv.ParseRlimit(k, val); !ok || err != nil {
			return fmt.Errorf("bad rlimit %q", v)
		}
		if spec.Rlimits == nil {
			spec.Rlimits = map[string]string{}
		}
		spec.Rlimits[k] = val
		return nil
	})
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cmd := fs.Args()
	if len(cmd) == 0 {
		fs.Usage()
		return 2
	}
	path, err := exec.LookPath(cmd[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "ct setpriv: %v\n", err)
		return 127
	}
	env := os.Environ()
	if os.Getenv("LISTEN_FDS") != "" {
		// Socket activation: LISTEN_PID names the process that owns the fds, which is us
		// and, after exec, the command.
		env = append(slices.DeleteFunc(env, func(kv string) bool { return strings.HasPrefix(kv, "LISTEN_PID=") }),
			"LISTEN_PID="+strconv.Itoa(os.Getpid()))
	}
	err = priv.Exec(spec, path, cmd, env)
	fmt.Fprintf(os.Stderr, "ct setpriv: %v\n", err)
	return 126
}
