package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"golang.org/x/term"

	"raitaro/internal/api"
	"raitaro/internal/client"
)

const backupUsage = `usage: raitaro backup [run | list TARGET | verify TARGET | restore TARGET SET [ROUND] | key | ssh-key
                      | add disk DISK [erase] | add sftp USER@HOST[:PORT] [FOLDER]
                      | add smb USER@HOST SHARE[/FOLDER] | add s3 KEY-ID@https://ENDPOINT BUCKET[/FOLDER]
                      | add rest USER@http://HOST:PORT [FOLDER] | remove TARGET]
"add ... --key" asks for the key of a backup that exists.`

func backupCmd(args []string) error {
	if len(args) == 0 {
		return backupStatus()
	}
	withKey := slices.Contains(args, "--key")
	args = slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == "--key" })
	r, action, rest := api.BackupRequest{}, args[0], args[1:]
	var out api.BackupReply
	call := func(what string) error { return client.CallSlow("POST", "/backup/"+what, r, &out) }
	switch {
	case action == "run" && len(rest) == 0:
	case action == "ssh-key" && len(rest) == 0:
		if err := call("ssh"); err != nil {
			return err
		}
		fmt.Println(out.PublicKey)
		return nil
	case action == "key" && len(rest) == 0:
		if err := call("key"); err != nil {
			return err
		}
		fmt.Println(out.Key)
		return nil
	case (action == "remove" || action == "verify" || action == "list") && len(rest) == 1:
		r.Target.ID = rest[0]
	case action == "restore" && (len(rest) == 2 || len(rest) == 3):
		r.Target.ID, r.Set = rest[0], rest[1]
		if r.Set == "shared-files" { // "files" is the app
			r.Set = "_files"
		}
		if len(rest) == 3 {
			r.Round = rest[2]
			break
		}
		if err := call("list"); err != nil {
			return err
		}
		i := slices.IndexFunc(out.Rounds, func(b api.BackupRound) bool { _, ok := b.Sets[r.Set]; return ok })
		if i < 0 {
			return fmt.Errorf("there is no backup of %s", rest[1])
		}
		r.Round = out.Rounds[i].ID
	case action == "add" && len(rest) >= 2:
		t := &r.Target
		t.Kind = rest[0]
		if t.Kind == "disk" {
			t.Disk, t.Erase = strings.TrimPrefix(rest[1], "/dev/"), len(rest) == 3 && rest[2] == "erase"
			break
		}
		i := strings.LastIndex(rest[1], "@")
		if i > 0 {
			t.User = rest[1][:i]
		}
		t.Address = rest[1][i+1:]
		if len(rest) > 2 {
			t.Path = rest[2]
		}
		if t.Kind != "sftp" {
			var err error
			if t.Secret, err = readHidden("  Password: "); err != nil {
				return err
			}
		}
	default:
		return errors.New(backupUsage)
	}
	if withKey {
		var err error
		if r.Key, err = readHidden("  Key of the backup: "); err != nil {
			return err
		}
	}
	if err := call(action); err != nil {
		return err
	}
	switch action {
	case "add":
		if out.Found {
			fmt.Println("  Connected. There is a backup in it already.")
		} else {
			fmt.Println("  Connected. The first backup begins within a minute.")
		}
		if out.Key != "" {
			fmt.Printf("\n  Everything is encrypted with this key. Without it no backup can be read,\n  so write it down and keep it with the 24 words, not on this node:\n\n    %s\n\n", out.Key)
		}
	case "list":
		for _, b := range out.Rounds {
			var sets []string
			for s := range b.Sets {
				sets = append(sets, strings.TrimPrefix(s, "_"))
			}
			slices.Sort(sets)
			fmt.Printf("  %s  %s  %s\n", time.Unix(b.At, 0).Format("2006-01-02 15:04"), b.ID, strings.Join(sets, " "))
		}
	case "remove":
		fmt.Println("  Gone from the list. What is in it stays there.")
	default:
		fmt.Println("  Begun. How it goes: raitaro backup")
	}
	return nil
}

// readHidden takes a line from a pipe, or asks without showing it.
func readHidden(prompt string) (string, error) {
	var data []byte
	var err error
	if term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Fprint(os.Stderr, prompt)
		data, err = term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
	} else { // one line after the other
		b := make([]byte, 1)
		for {
			if _, e := os.Stdin.Read(b); e == io.EOF || b[0] == '\n' {
				break
			} else if e != nil {
				return "", e
			}
			data = append(data, b[0])
		}
	}
	return strings.TrimSpace(string(data)), err
}

func backupStatus() error {
	var b api.Backup
	if err := client.CallSlow("GET", "/backup", nil, &b); err != nil {
		return err
	}
	if len(b.Targets) == 0 {
		fmt.Println("  No backups yet.\n\n" + backupUsage)
		return nil
	}
	for _, t := range b.Targets {
		fmt.Printf("  %-12s %-5s %s\n", t.ID, t.Kind, strings.TrimSpace(t.Title+" "+t.Path))
		for _, m := range b.Machines {
			s, ok := m.States[t.ID]
			if t.Kind == "disk" && t.Machine != "" && t.Machine != m.ID {
				continue
			}
			day := func(at int64) string {
				if at == 0 {
					return "never"
				}
				return time.Unix(at, 0).Format("2006-01-02 15:04")
			}
			line := "    " + m.Name + ": "
			switch {
			case m.Offline:
				line += "not reachable"
			case !ok:
				line += "nothing yet"
			default:
				line += "last " + day(s.At)
				if s.Verified > 0 { // the active machine checks for all
					line += ", checked " + day(s.Verified)
				}
				if s.ChannelsTried > 0 { // sent by itself at every change
					line += ", channel backup " + day(s.ChannelsAt)
					if s.ChannelsTried > s.ChannelsAt {
						line += " (a later one did not get through)"
					}
				}
				if s.Error != "" {
					line += ", failed: " + s.Error
				}
			}
			fmt.Println(line)
		}
	}
	for _, m := range b.Machines {
		if j := m.Job; j != nil {
			fmt.Printf("  %s: %s %s %s", m.Name, j.Phase, j.Target, j.Set)
			if j.Progress >= 0 {
				fmt.Printf(" %.0f %%", j.Progress*100)
			}
			if j.Error != "" {
				fmt.Printf(" failed: %s", j.Error)
			}
			fmt.Println()
		}
	}
	return nil
}

func notifyCmd(args []string) error {
	var c api.Notify
	if err := client.Call("GET", "/notify", nil, &c); err != nil {
		return err
	}
	switch {
	case len(args) == 0:
		if c.Npub == "" && c.URL == "" {
			fmt.Println("  Nobody is told when something is wrong. raitaro notify npub NPUB, or url URL")
			return nil
		}
		fmt.Printf("  to    %s\n  from  %s\n", strings.TrimSpace(c.Npub+" "+c.URL), c.From)
		return nil
	case args[0] == "test" && len(args) == 1:
		if err := client.CallSlow("POST", "/notify/test", struct{}{}, nil); err != nil {
			return err
		}
		fmt.Println("  Sent.")
		return nil
	case args[0] == "off" && len(args) == 1:
		c = api.Notify{}
	case args[0] == "npub" && len(args) == 2:
		c.Npub = args[1]
	case args[0] == "url" && len(args) == 2:
		c.URL = args[1]
	default:
		return errors.New("usage: raitaro notify [npub NPUB | url URL | off | test]")
	}
	return client.CallSlow("POST", "/notify", c, nil)
}
