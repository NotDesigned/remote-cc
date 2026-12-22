package cli

import (
	"errors"
	"fmt"
	"strings"

	"remote-cc/internal/remote"
)

// invocation is a parsed command line.
type invocation struct {
	cmd     *command
	target  remote.Target // ssh options and -v (Dest left for the command)
	pos     []string      // positional arguments
	after   []string      // everything after "--"
	str     map[string]string
	list    map[string][]string
	on      map[string]bool
	version string // rcc's own
}

func (in *invocation) s(name string) string   { return in.str[name] }
func (in *invocation) b(name string) bool     { return in.on[name] }
func (in *invocation) l(name string) []string { return in.list[name] }

// sshValue and sshBool are the ssh options a remote command passes through.
var (
	sshValue = map[string]bool{"-p": true, "-i": true, "-J": true, "-o": true, "-F": true, "-l": true}
	sshBool  = map[string]bool{"-4": true, "-6": true, "-A": true, "-C": true, "-q": true}
)

// sshOptions names them in the help.
const sshOptions = "-p PORT -i KEY -J JUMP -o OPT -F CONFIG -l USER -4 -6 -A -C -q"

// errHelp is parse's answer to -h / --help.
var errHelp = errors.New("help requested")

// parse splits args into ssh options (and -v…) when the command takes them,
// the command's own options, positional arguments, and everything after
// "--". Options and positional arguments may be mixed.
func parse(c *command, args []string) (*invocation, error) {
	in := &invocation{cmd: c, str: map[string]string{}, list: map[string][]string{}, on: map[string]bool{}}
	own := map[string]option{}
	for _, o := range c.opts {
		own[o.name] = o
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		value := func() (string, error) {
			if i+1 >= len(args) {
				return "", fmt.Errorf("%s needs a value", a)
			}
			i++
			return args[i], nil
		}
		switch {
		case a == "--":
			in.after = args[i+1:]
			return in, nil
		case a == "-h" || a == "--help":
			return in, errHelp
		case own[a].name != "": // before the ssh options: serve's -q is its own
			if own[a].arg == "" {
				in.on[a] = true
				break
			}
			v, err := value()
			if err != nil {
				return nil, err
			}
			if own[a].many {
				in.list[a] = append(in.list[a], v)
			} else {
				in.str[a] = v
			}
		case c.ssh && len(a) >= 2 && a[0] == '-' && strings.Trim(a[1:], "v") == "":
			// -v: rcc verbose; each extra v raises ssh's log level.
			in.target.Verbose = true
			if n := min(3, len(a)-2); n > 0 {
				in.target.Args = append(in.target.Args, "-o", fmt.Sprintf("LogLevel=DEBUG%d", n))
			}
		case c.ssh && sshValue[a]:
			v, err := value()
			if err != nil {
				return nil, err
			}
			in.target.Args = append(in.target.Args, a, v)
		case c.ssh && sshBool[a]:
			in.target.Args = append(in.target.Args, a)
		case strings.HasPrefix(a, "-") && len(a) > 1:
			return nil, fmt.Errorf("unknown option %s", a)
		default:
			in.pos = append(in.pos, a)
		}
	}
	return in, nil
}
