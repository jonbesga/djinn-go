package djinn

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"reflect"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"djinn/migrations"
	"djinn/orm"
	"djinn/web"
)

// Command is a management command, run as "<program> name args...".
type Command struct {
	Name string
	Args string // usage, such as "<app> [name]"
	Help string
	Run  func(ctx context.Context, c *Call) error
}

// Call is one invocation of a command.
type Call struct {
	Args    []string
	Out     io.Writer
	Project *Project
	Env     *web.Env
}

// ErrUsage makes the program print a command's usage.
var ErrUsage = errors.New("wrong arguments")

var builtins = []Command{
	{"runserver", "[address]", "Serve the project (default 127.0.0.1:8000)", runserver},
	{"migrate", "[app] [migration|zero]", "Apply or undo database migrations", migrate},
	{"makemigrations", "[-name x] [-empty] [-check] [app...]", "Write migrations for changed models", makemigrations},
	{"showmigrations", "", "List migrations and whether they are applied", showmigrations},
	{"sqlmigrate", "[-backwards] <app> <migration>", "Print the SQL of a migration", sqlmigrate},
	{"routes", "", "List every URL pattern", routes},
	{"check", "", "Check the project for problems", check},
}

// Main runs the command named on the command line and exits.
func (p Project) Main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := p.Execute(ctx, os.Stdout, os.Args[1:]...); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		stop()
		os.Exit(1)
	}
}

// Execute runs one management command.
func (p *Project) Execute(ctx context.Context, out io.Writer, args ...string) error {
	env, handler, err := p.build()
	if err != nil {
		return err
	}
	commands := append([]Command{}, builtins...)
	for _, a := range p.Apps {
		commands = append(commands, a.Commands...)
	}
	commands = append(commands, p.Commands...)
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "Commands:")
		for _, c := range commands {
			fmt.Fprintf(w, "  %s\t%s\n", strings.TrimSpace(c.Name+" "+c.Args), c.Help)
		}
		return w.Flush()
	}
	for _, c := range commands {
		if c.Name != args[0] {
			continue
		}
		ctx = context.WithValue(ctx, handlerKey{}, handler)
		err := c.Run(ctx, &Call{Args: args[1:], Out: out, Project: p, Env: env})
		if errors.Is(err, ErrUsage) {
			return fmt.Errorf("%w; usage: %s %s", err, c.Name, c.Args)
		}
		return err
	}
	return fmt.Errorf("unknown command %q; run help for a list", args[0])
}

type handlerKey struct{}

func (c *Call) flags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

func (c *Call) parse(fs *flag.FlagSet) error {
	if err := fs.Parse(c.Args); err != nil {
		return fmt.Errorf("%w: %v", ErrUsage, err)
	}
	c.Args = fs.Args()
	return nil
}

func runserver(ctx context.Context, c *Call) error {
	addr := "127.0.0.1:8000"
	switch {
	case len(c.Args) > 1:
		return ErrUsage
	case len(c.Args) == 1:
		if addr = c.Args[0]; !strings.Contains(addr, ":") {
			addr = "127.0.0.1:" + addr
		}
	}
	if pending, err := unapplied(ctx, c); err != nil {
		return err
	} else if pending > 0 {
		fmt.Fprintf(c.Out, "Warning: %d migration(s) are not applied. Run migrate.\n", pending)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           ctx.Value(handlerKey{}).(http.Handler),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	fmt.Fprintf(c.Out, "Serving at http://%s/ (Ctrl+C to stop)\n", ln.Addr())
	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(ln) }()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	// Let requests in progress finish.
	grace, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return srv.Shutdown(grace)
}

func unapplied(ctx context.Context, c *Call) (int, error) {
	g, err := migrations.Load(c.Project.labels())
	if err != nil {
		return 0, err
	}
	list, err := g.Status(ctx, c.Env.DB)
	n := 0
	for _, s := range list {
		if !s.Applied {
			n++
		}
	}
	return n, err
}

func migrate(ctx context.Context, c *Call) error {
	if len(c.Args) > 2 {
		return ErrUsage
	}
	g, err := migrations.Load(c.Project.labels())
	if err != nil {
		return err
	}
	var t migrations.Target
	if len(c.Args) > 0 {
		t.App = c.Args[0]
	}
	if len(c.Args) > 1 {
		t.Name = c.Args[1]
	}
	n := 0
	err = g.Migrate(ctx, c.Env.DB, t, func(k migrations.Key, backwards bool) {
		n++
		verb := "Applied"
		if backwards {
			verb = "Undid"
		}
		fmt.Fprintf(c.Out, "  %s %s\n", verb, k)
	})
	if err != nil {
		return err
	}
	if n == 0 {
		fmt.Fprintln(c.Out, "Nothing to migrate.")
	}
	if changes, err := g.Changes(""); err == nil && len(changes) > 0 && t.App == "" {
		fmt.Fprintln(c.Out, "Some models have changes that are not in a migration. Run makemigrations.")
	}
	return nil
}

func makemigrations(ctx context.Context, c *Call) error {
	fs := c.flags("makemigrations")
	name := fs.String("name", "", "")
	empty := fs.Bool("empty", false, "")
	check := fs.Bool("check", false, "")
	if err := c.parse(fs); err != nil {
		return err
	}
	apps := map[string]App{}
	for _, a := range c.Project.Apps {
		apps[a.Label] = a
	}
	for _, label := range c.Args {
		if _, ok := apps[label]; !ok {
			return fmt.Errorf("no app is labelled %q", label)
		}
	}
	g, err := migrations.Load(c.Project.labels())
	if err != nil {
		return err
	}
	var changes []migrations.Migration
	if *empty {
		if len(c.Args) != 1 {
			return fmt.Errorf("%w: -empty needs exactly one app", ErrUsage)
		}
		changes = append(changes, g.Empty(c.Args[0], *name))
	} else if changes, err = g.Changes(*name, c.Args...); err != nil {
		return err
	}
	if len(changes) == 0 {
		fmt.Fprintln(c.Out, "No changes detected.")
		return nil
	}
	for _, m := range changes {
		path := "(not written)"
		if !*check {
			dir, pkg, err := source(ctx, apps[m.App])
			if err != nil {
				return err
			}
			if path, err = migrations.Write(m, dir, pkg); err != nil {
				return err
			}
		}
		fmt.Fprintf(c.Out, "%s: %s\n", m.App, path)
		for _, op := range m.Operations {
			fmt.Fprintf(c.Out, "  - %s\n", op.Describe())
		}
	}
	if *check {
		return errors.New("some models have changes that are not in a migration")
	}
	return nil
}

// source locates an app's package on disk with the go command.
func source(ctx context.Context, a App) (dir, pkg string, err error) {
	target := a.Dir
	if target == "" {
		if len(a.Models) == 0 {
			return "", "", fmt.Errorf("app %q has no models; set its Dir", a.Label)
		}
		if target = reflect.Indirect(reflect.ValueOf(a.Models[0])).Type().PkgPath(); target == "main" {
			target = "."
		}
	}
	cmd := exec.CommandContext(ctx, "go", "list", "-f", "{{.Name}}\n{{.Dir}}", target)
	if a.Dir != "" {
		cmd.Dir, cmd.Args[len(cmd.Args)-1] = a.Dir, "."
	}
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return "", "", fmt.Errorf("finding the source of app %q (run this from inside your module): %w", a.Label, err)
	}
	pkg, dir, _ = strings.Cut(strings.TrimSpace(string(out)), "\n")
	return dir, pkg, nil
}

func showmigrations(ctx context.Context, c *Call) error {
	g, err := migrations.Load(c.Project.labels())
	if err != nil {
		return err
	}
	list, err := g.Status(ctx, c.Env.DB)
	if err != nil {
		return err
	}
	for _, s := range list {
		mark := " "
		if s.Applied {
			mark = "X"
		}
		fmt.Fprintf(c.Out, "[%s] %s\n", mark, s.Key)
	}
	return nil
}

func sqlmigrate(ctx context.Context, c *Call) error {
	fs := c.flags("sqlmigrate")
	backwards := fs.Bool("backwards", false, "")
	if err := c.parse(fs); err != nil {
		return err
	}
	if len(c.Args) != 2 {
		return ErrUsage
	}
	g, err := migrations.Load(c.Project.labels())
	if err != nil {
		return err
	}
	stmts, err := g.SQL(ctx, c.Env.DB.Dialect(), c.Args[0], c.Args[1], *backwards)
	for _, s := range stmts {
		fmt.Fprintln(c.Out, s+";")
	}
	return err
}

func routes(_ context.Context, c *Call) error {
	w := tabwriter.NewWriter(c.Out, 0, 4, 2, ' ', 0)
	for _, p := range c.Env.Router.Patterns() {
		fmt.Fprintf(w, "/%s\t%s\n", p[0], p[1])
	}
	return w.Flush()
}

func check(ctx context.Context, c *Call) error {
	// Settings, models and routes were checked on the way here.
	g, err := migrations.Load(c.Project.labels())
	if err != nil {
		return err
	}
	s := c.Env.Settings
	warn := func(bad bool, msg string) {
		if bad {
			fmt.Fprintln(c.Out, "Warning:", msg)
		}
	}
	changes, err := g.Changes("")
	if err != nil {
		return err
	}
	warn(len(changes) > 0, "some models have changes that are not in a migration")
	warn(s.Debug, "Debug is on; turn it off in production")
	warn(!s.Debug && !s.SSLRedirect, "SSLRedirect is off; fine only if a proxy handles HTTPS")
	if err := orm.CheckRelations(); err != nil {
		return err
	}
	fmt.Fprintln(c.Out, "Check finished.")
	return nil
}
