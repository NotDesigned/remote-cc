package cli

import (
	"fmt"
	"io"
	"os"
	"strings"

	"remote-cc/internal/remote"
)

// synopsis is "remote-cc NAME ARGS", with the program's own name.
func (c *command) synopsis(options string) string {
	return strings.Join(strings.Fields(remote.Prog+" "+c.name+" "+options+" "+c.args), " ")
}

// usageLine is the synopsis of a command's own help and of a wrong use.
func (c *command) usageLine() string {
	if len(c.opts) == 0 && !c.ssh {
		return "usage: " + c.synopsis("")
	}
	return "usage: " + c.synopsis("[options]")
}

// usage is the overview: every command, grouped. The options are in
// `help COMMAND`.
func usage(w io.Writer) {
	var list []*command
	for _, c := range commands {
		if c.group != "" {
			list = append(list, c)
		}
	}
	width, group := listWidth(list), ""
	for _, c := range list {
		if c.group != group {
			if group != "" {
				fmt.Fprintln(w)
			}
			fmt.Fprintf(w, "%s:\n", c.group)
			group = c.group
		}
		fmt.Fprint(w, listLine(c, width))
	}
	fmt.Fprintf(w, "\noptions and details: %s help COMMAND\n", remote.Prog)
}

// groupUsage lists the commands under one noun ("user", "rcb", …).
func groupUsage(w io.Writer, noun string) {
	var list []*command
	for _, c := range commands {
		if strings.HasPrefix(c.name, noun+" ") {
			list = append(list, c)
		}
	}
	width := listWidth(list)
	for _, c := range list {
		fmt.Fprint(w, listLine(c, width))
	}
	fmt.Fprintf(w, "\noptions and details: %s help %s COMMAND\n", remote.Prog, noun)
}

// listWidth is the column the summaries start at (a longer synopsis has its
// summary on the next line).
func listWidth(list []*command) int {
	const max = 44
	w := 0
	for _, c := range list {
		if n := len(c.synopsis("")); n <= max && n > w {
			w = n
		}
	}
	return w
}

func listLine(c *command, width int) string { return defLine(c.synopsis(""), c.summary, width) }

// defLine is an indented name and its text, which starts at column width+4;
// further lines of the text are aligned with it.
func defLine(name, text string, width int) string {
	margin := strings.Repeat(" ", width+4)
	text = strings.ReplaceAll(text, "\n", "\n"+margin)
	if len(name) > width {
		return "  " + name + "\n" + margin + text + "\n"
	}
	return fmt.Sprintf("  %-*s  %s\n", width, name, text)
}

// next prints what to run next, aligned like the help.
func next(steps ...def) {
	width := 0
	for _, s := range steps {
		width = max(width, len(s.name))
	}
	for _, s := range steps {
		fmt.Print(defLine(s.name, s.text, width))
	}
}

// commandHelp is one command's help: what it does, its arguments, options
// and variables.
func commandHelp(w io.Writer, c *command) {
	fmt.Fprintf(w, "%s\n", c.usageLine())
	if c.summary != "" {
		fmt.Fprintf(w, "\n%s\n", c.summary)
	}
	section := func(title string, defs []def) {
		if len(defs) == 0 {
			return
		}
		fmt.Fprintln(w)
		if title != "" {
			fmt.Fprintf(w, "%s:\n", title)
		}
		width := 0
		for _, d := range defs {
			width = max(width, len(d.name))
		}
		for _, d := range defs {
			fmt.Fprint(w, defLine(d.name, d.text, width))
		}
	}
	section("", c.help)
	var opts []def
	for _, o := range c.opts {
		opts = append(opts, def{strings.TrimSpace(o.name + " " + o.arg), o.help})
	}
	if c.ssh {
		opts = append(opts, def{"-v, -vv, …", "say what happens; more v's: ssh too"})
	}
	section("options", opts)
	section("environment", c.env)
	if c.ssh {
		fmt.Fprint(w, "\nssh options: "+sshOptions+"\n")
	}
}

// runHelp: help [COMMAND…].
func runHelp(in *invocation) int {
	if len(in.pos) == 0 {
		usage(os.Stdout)
		return 0
	}
	c, rest, noun := lookup(in.pos)
	switch {
	case noun != "":
		groupUsage(os.Stdout, noun)
	case c != nil && len(rest) == 0:
		commandHelp(os.Stdout, c)
	default:
		fmt.Fprintf(os.Stderr, "rcc: no command %q (see: %s help)\n", strings.Join(in.pos, " "), remote.Prog)
		return 2
	}
	return 0
}
