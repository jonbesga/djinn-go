package auth

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"djinn"
	"djinn/orm"

	"golang.org/x/term"
)

// passwordEnv lets scripts supply a password without it showing up in the
// process list.
const passwordEnv = "DJINN_PASSWORD"

var commands = []djinn.Command{
	{Name: "createsuperuser", Args: "[-username x] [-email x]", Help: "Create an administrator (asks for the password, or reads " + passwordEnv + ")", Run: createSuperuser},
	{Name: "changepassword", Args: "<username>", Help: "Change a user's password", Run: changePassword},
}

func createSuperuser(ctx context.Context, c *djinn.Call) error {
	fs := flag.NewFlagSet("createsuperuser", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	username := fs.String("username", "", "")
	email := fs.String("email", "", "")
	if err := fs.Parse(c.Args); err != nil || fs.NArg() > 0 {
		return djinn.ErrUsage
	}
	if *username == "" {
		fmt.Fprint(c.Out, "Username: ")
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if *username = strings.TrimSpace(line); *username == "" {
			return errors.Join(errors.New("a username is required"), err)
		}
	}
	password, err := askPassword(c.Out)
	if err != nil {
		return err
	}
	_, err = CreateUser(ctx, c.Env.DB, *username, *email, password, func(u *User) { u.IsStaff, u.IsSuperuser = true, true })
	if orm.IsUniqueViolation(err) {
		return fmt.Errorf("there is already a user named %q", *username)
	}
	if err == nil {
		fmt.Fprintf(c.Out, "Created administrator %s.\n", *username)
	}
	return err
}

func changePassword(ctx context.Context, c *djinn.Call) error {
	if len(c.Args) != 1 {
		return djinn.ErrUsage
	}
	u, err := orm.Objects[User](c.Env.DB).Get(ctx, orm.Q{"username": c.Args[0]})
	if err != nil {
		return err
	}
	password, err := askPassword(c.Out)
	if err != nil {
		return err
	}
	if err := ValidatePassword(password, u.Username); err != nil {
		return err
	}
	u.SetPassword(password)
	return c.Env.DB.Save(ctx, u, "password")
}

func askPassword(out io.Writer) (string, error) {
	if p := os.Getenv(passwordEnv); p != "" {
		return p, nil
	}
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return "", fmt.Errorf("set %s when not running in a terminal", passwordEnv)
	}
	var entries [2]string
	for i, prompt := range []string{"Password: ", "Password (again): "} {
		fmt.Fprint(out, prompt)
		b, err := term.ReadPassword(fd)
		fmt.Fprintln(out)
		if err != nil {
			return "", err
		}
		entries[i] = string(b)
	}
	if entries[0] != entries[1] {
		return "", errors.New("the passwords do not match")
	}
	return entries[0], nil
}
