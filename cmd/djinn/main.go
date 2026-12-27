// Command djinn creates new projects and apps.
//
//	djinn startproject mysite    a runnable project in ./mysite
//	djinn startapp blog          an app package in ./blog
package main

import (
	"crypto/rand"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

//go:embed all:skeleton
var skeleton embed.FS

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}

var validName = regexp.MustCompile(`^[a-z][a-z0-9]*$`)

func run(args []string) error {
	if len(args) != 2 || (args[0] != "startproject" && args[0] != "startapp") {
		return errors.New("usage: djinn startproject <name> | djinn startapp <name>")
	}
	name := args[1]
	if !validName.MatchString(name) || name == "djinn" || name == "main" {
		return fmt.Errorf("%q cannot be used as a name; use lower-case letters and digits", name)
	}
	if args[0] == "startapp" {
		if err := write("app", name, name); err != nil {
			return err
		}
		fmt.Printf("Created %s/. Now import it in main.go and add %s.App to Apps and %s.Routes to Routes.\n", name, name, name)
		return nil
	}
	if err := write("project", name, name); err != nil {
		return err
	}
	// Until djinn is published, point new projects at this checkout.
	_, file, _, _ := runtime.Caller(0)
	root := filepath.Dir(filepath.Dir(filepath.Dir(file)))
	if _, err := os.Stat(filepath.Join(root, "djinn.go")); err != nil {
		return fmt.Errorf("the project was created, but the djinn source was not found at %s; add a replace directive to go.mod by hand", root)
	}
	for _, cmd := range [][]string{
		{"mod", "init", name},
		{"mod", "edit", "-require=djinn@v0.0.0", "-replace=djinn=" + root},
		{"mod", "tidy"},
	} {
		c := exec.Command("go", cmd...)
		c.Dir = name
		if out, err := c.CombinedOutput(); err != nil {
			return fmt.Errorf("go %s: %w\n%s", strings.Join(cmd, " "), err, out)
		}
	}
	fmt.Printf("Created %s/. Next:\n\n  cd %s\n  go run . migrate\n  go run . createsuperuser\n  go run . runserver\n", name, name)
	return nil
}

// write copies a skeleton into a new directory. "NAME" in file names and
// contents becomes name.
func write(kind, name, dir string) error {
	if err := os.Mkdir(dir, 0o755); err != nil {
		return err
	}
	replace := strings.NewReplacer("NAME", name, "SECRET", rand.Text()+rand.Text())
	root := "skeleton/" + kind
	return fs.WalkDir(skeleton, root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == root {
			return err
		}
		target := filepath.Join(dir, strings.TrimSuffix(replace.Replace(strings.TrimPrefix(path, root+"/")), ".tmpl"))
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		src, err := skeleton.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, []byte(replace.Replace(string(src))), 0o644)
	})
}
