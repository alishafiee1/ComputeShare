//go:build !windows

package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/alishafiee1/computeshare-client/internal/node/spaces"
)

// usageError marks a mistake in the command line (exit code exitUsage).
type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

const servicesUsage = "usage: csnode services add <name> --space <space> --port <port> | services ls | services show <name> | services rm <name>"

// cmdServices is `csnode services add|ls|show|rm`: the owner's registry of simple service names
// that point to a port inside one user space (card 031).
func cmdServices(args []string) {
	if err := runServices(args, os.Stdout); err != nil {
		var ue usageError
		if errors.As(err, &ue) {
			die(exitUsage, "%v", err)
		}
		die(exitErr, "%v", err)
	}
}

// runServices does the work of cmdServices and returns errors instead of exiting.
func runServices(args []string, out io.Writer) error {
	if len(args) < 1 {
		return usageError{servicesUsage}
	}
	r := spaces.NewServices()
	switch args[0] {
	case "add":
		// flags may come before or after the name
		var name string
		var rest []string
		for i := 1; i < len(args); i++ {
			if strings.HasPrefix(args[i], "-") {
				rest = append(rest, args[i])
				if !strings.Contains(args[i], "=") && i+1 < len(args) {
					rest = append(rest, args[i+1])
					i++
				}
			} else if name == "" {
				name = args[i]
			} else {
				return usageError{"too many arguments. " + servicesUsage}
			}
		}
		fs := flag.NewFlagSet("services add", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		space := fs.String("space", "", "user space the service runs in")
		port := fs.Int("port", 0, "port inside the space")
		if err := fs.Parse(rest); err != nil {
			return usageError{fmt.Sprintf("%v. %s", err, servicesUsage)}
		}
		if name == "" || *space == "" || *port == 0 {
			return usageError{"name, --space and --port are required. " + servicesUsage}
		}
		if err := r.Register(name, *space, *port); err != nil {
			return err
		}
		fmt.Fprintf(out, "registered %s -> space %s port %d\n", name, *space, *port)
	case "ls", "list":
		list, err := r.List()
		if err != nil {
			return err
		}
		if len(list) == 0 {
			fmt.Fprintln(out, "no services registered (csnode services add <name> --space <space> --port <port>)")
			return nil
		}
		fmt.Fprintf(out, "%-32s %-24s %s\n", "NAME", "SPACE", "PORT")
		for _, s := range list {
			fmt.Fprintf(out, "%-32s %-24s %d\n", s.Name, s.Space, s.Port)
		}
	case "show":
		if len(args) != 2 {
			return usageError{"usage: csnode services show <name>"}
		}
		s, err := r.Get(args[1])
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "name:  %s\nspace: %s\nport:  %d\n", s.Name, s.Space, s.Port)
	case "rm", "remove":
		if len(args) != 2 {
			return usageError{"usage: csnode services rm <name>"}
		}
		if err := r.Remove(args[1]); err != nil {
			return err
		}
		fmt.Fprintln(out, "removed", args[1])
	default:
		return usageError{fmt.Sprintf("unknown services command %q. %s", args[0], servicesUsage)}
	}
	return nil
}
