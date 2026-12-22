package main

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/term"

	"raitaro/internal/api"
	"raitaro/internal/client"
)

// consoleLogo is the Raitaro mark (web/favicon.svg) in half blocks, two pixels to
// a character. The font of the Linux console has these three glyphs.
const consoleLogo = `        ▄▄██▄▄
     ▄▄██▀▀▀▀██▄▄
 ▄▄███▀        ▀███▄▄
██▀▀              ▀▀██
██   ▄████████████  ██
██  ██▀    ██       ██
██  ▀██▄▄▄▄██       ██
██    ▄██▀ ██       ██
██  ▄██▀   ██       ██
██▄▄              ▄▄██
 ▀▀███▄        ▄███▀▀
     ▀▀██▄▄▄▄██▀▀
        ▀▀██▀▀`

// headLines are the logo and the version. Where they would push the rest off
// the screen (room is what is left for them) the name has to do.
func headLines(st style, room int) []string {
	name := "  " + st.title("RAITARO") + st.dim("  "+version)
	var out []string
	for l := range strings.SplitSeq(consoleLogo, "\n") {
		out = append(out, "  "+st.title(l))
	}
	if out = append(out, "", name, ""); len(out) > room {
		return []string{name, ""}
	}
	return out
}

// console is the screen on the machine itself. Whoever stands in front of it
// may pair a browser and switch the machine off, but gets no shell.
func console() error {
	signal.Ignore(syscall.SIGINT, syscall.SIGQUIT, syscall.SIGTSTP)
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return errors.New("the console needs a terminal")
	}
	defer fmt.Print("\x1b[?25h")
	showQR, msg, last := false, "", ""
	for {
		s, err := client.Status()
		var body []string
		menu := "[c] connect a phone or browser   [l] logs   [r] restart   [o] switch off"
		st := style(true)
		switch {
		case err != nil:
			body = []string{"  " + st.warn("Starting ...")}
		case !s.Configured || showQR:
			var p api.Pairing
			if err := client.Call("POST", "/pairing", nil, &p); err != nil {
				body = []string{"  " + st.bad(err.Error())}
				break
			}
			body = pairingLines(s, p, st)
			for _, p := range s.Problems {
				body = append(body, "  "+st.bad(p))
			}
			if s.Configured {
				menu = "[b] back"
			} else {
				menu = "[s] set up right here instead   [r] restart   [o] switch off"
			}
		default:
			for _, l := range statusLines(s, st) {
				body = append(body, "  "+l)
			}
			if s.Lightning.State == "no-wallet" {
				menu = "[w] create the wallet   " + menu
			}
		}
		if msg != "" {
			body = append(body, "", "  "+st.warn(msg))
		}
		_, rows, err := term.GetSize(fd)
		if err != nil {
			rows = 24
		}
		lines := append(headLines(st, rows-len(body)-2), body...)
		frame := center(append(lines, "", "  "+menu), fd)
		if frame != last { // a serial line is slow: draw only what is new
			fmt.Print("\x1b[0m\x1b[?25l\x1b[H\x1b[2J" + frame)
			last = frame
		}
		key := readKey(fd, 2*time.Second)
		if key == 0 {
			continue
		}
		msg = ""
		switch {
		case key == 's' && err == nil && !s.Configured:
			msg = dialog(func() error { return setup(nil, newPrompt(os.Stdin, os.Stdout)) })
		case key == 'w' && s.Lightning.State == "no-wallet":
			msg = dialog(func() error { return wallet(newPrompt(os.Stdin, os.Stdout)) })
		case key == 'c' && s.Configured:
			showQR = true
		case key == 'b':
			showQR = false
		case key == 'l' && s.Configured:
			msg = dialog(showLogs)
		case key == 'r', key == 'o':
			action, word := "reboot", "restart"
			if key == 'o' {
				action, word = "poweroff", "switch off"
			}
			msg = dialog(func() error {
				yes, err := newPrompt(os.Stdin, os.Stdout).ask("Really "+word+"? Type yes", "")
				if err != nil || yes != "yes" {
					return errCancelled
				}
				return client.Call("POST", "/power", api.Power{Action: action}, nil)
			})
		}
		last = ""
	}
}

// center places the lines in the middle of a big screen. A serial line does not
// know its size and gets them at the top left.
func center(lines []string, fd int) string {
	w, h, err := term.GetSize(fd)
	if err != nil {
		w, h = 80, 24
	}
	left := strings.Repeat(" ", max((w-84)/2, 0))
	top := strings.Repeat("\r\n", max((h-len(lines))/2, 0))
	return top + left + strings.Join(lines, "\r\n"+left)
}

// dialog clears the screen for something that asks questions in normal line
// mode, and returns what to show afterwards.
func dialog(f func() error) string {
	fmt.Print("\x1b[0m\x1b[H\x1b[2J\x1b[?25h\r\n")
	err := f()
	// Clears the screen and, on terminals that have one, the scrollback: a seed
	// may have been on it.
	fmt.Print("\x1b[H\x1b[2J\x1b[3J")
	if err != nil && !errors.Is(err, errCancelled) {
		return err.Error()
	}
	return ""
}

func showLogs() error {
	p := newPrompt(os.Stdin, os.Stdout)
	name, err := p.ask("bitcoind, lnd, postgres, tor or raitarod", "bitcoind")
	if err != nil {
		return err
	}
	var out struct{ Text string }
	if err := client.Call("GET", "/logs/"+name+"?lines=18", nil, &out); err != nil {
		return err
	}
	for l := range strings.SplitSeq(strings.TrimSpace(out.Text), "\n") {
		// Log text comes from strangers too (peer names): no control characters.
		l = strings.Map(func(r rune) rune {
			if r < 32 || r == 127 || (r >= 0x80 && r < 0xa0) {
				return -1
			}
			return r
		}, l)
		fmt.Println(string([]rune(l)[:min(len([]rune(l)), 78)]))
	}
	_, err = p.ask("\n  Enter goes back", "")
	return err
}

// readKey waits for one key, 0 = none.
func readKey(fd int, wait time.Duration) byte {
	old, err := term.MakeRaw(fd)
	if err != nil {
		time.Sleep(wait)
		return 0
	}
	defer term.Restore(fd, old)
	n, _ := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, int(wait.Milliseconds()))
	if n <= 0 {
		return 0
	}
	b := make([]byte, 16)
	if n, err = os.Stdin.Read(b); err != nil || n != 1 { // longer = arrow or function key
		return 0
	}
	if b[0] >= 'A' && b[0] <= 'Z' {
		b[0] += 'a' - 'A'
	}
	return b[0]
}
