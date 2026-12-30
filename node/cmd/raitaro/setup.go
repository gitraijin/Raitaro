package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"raitaro/internal/api"
	"raitaro/internal/client"
	"raitaro/internal/node"
)

var errCancelled = errors.New("cancelled")

type prompt struct {
	in  *bufio.Reader
	out io.Writer
}

func newPrompt(in io.Reader, out io.Writer) *prompt { return &prompt{bufio.NewReader(in), out} }

func (p *prompt) ask(question, def string) (string, error) {
	if def != "" {
		question += " [" + def + "]"
	}
	fmt.Fprintf(p.out, "  %s: ", question)
	line, err := p.in.ReadString('\n')
	if err != nil && line == "" {
		return "", errCancelled
	}
	if line = strings.TrimSpace(line); line == "" {
		return def, nil
	}
	return line, nil
}

func setup(args []string, p *prompt) error {
	s := api.Setup{}
	f := flag.NewFlagSet("setup", flag.ContinueOnError)
	f.StringVar(&s.Chain, "chain", "", "full or prune")
	f.IntVar(&s.PruneGB, "prune-gb", 0, "GB of blocks a prune node keeps")
	f.StringVar(&s.Name, "name", "", "name of the node")
	f.StringVar(&s.Network, "network", "signet", "signet, mainnet (needs --accept-test-build) or regtest")
	f.BoolVar(&s.AcceptTestBuild, "accept-test-build", false, "confirm mainnet: real bitcoin on a test build, small amounts")
	f.StringVar(&s.Lightning, "lightning", "", "lnd or cln (Core Lightning); fixed once there is a wallet")
	f.StringVar(&s.Encrypt, "encrypt", "", "disk encryption: off, tpm, tpm-pin or passphrase")
	f.StringVar(&s.EncryptPass, "encrypt-pass", "", "passphrase for an encrypted disk")
	f.StringVar(&s.EncryptPin, "encrypt-pin", "", "PIN for a tpm-pin encrypted disk")
	f.BoolVar(&s.NoCount, "no-count", false, "look for new versions without saying which one this node has")
	if err := f.Parse(args); err != nil {
		return err
	}
	st, err := client.Status()
	if err != nil {
		return err
	}
	if st.Configured {
		return errors.New("this node is already set up")
	}
	if s.Chain == "" {
		if s.Name, err = p.ask("Name of this node", "Raitaro"); err != nil {
			return err
		}
		net := "The network is signet (test coins)."
		if s.Network == "mainnet" {
			net = "The network is mainnet (real bitcoin -- a test build, small amounts)."
		}
		fmt.Fprintf(p.out, "\n  full   keeps every block, takes the most space\n"+
			"  prune  checks every block but keeps only the newest ones\n"+
			"  This disk has %d GB free. %s\n\n", st.DiskFree/1e9, net)
		if s.Chain, err = p.ask("full or prune", "full"); err != nil {
			return err
		}
		if s.Chain == "prune" {
			gb, err := p.ask("GB of blocks to keep", "50")
			if err != nil {
				return err
			}
			if s.PruneGB, err = strconv.Atoi(gb); err != nil {
				return errors.New("that is not a number")
			}
		}
		fmt.Fprintf(p.out, "\n  Lightning: lnd (the tested one) or cln (Core Lightning, new here).\n"+
			"  Channels cannot move from one to the other later\n"+
			"  without closing them all.\n")
		if s.Lightning, err = p.ask("lightning: lnd or cln", "lnd"); err != nil {
			return err
		}
		fmt.Fprintf(p.out, "\n  Electrum server: fulcrum, electrs, electrumx, none, external.\n")
		el := "fulcrum"
		if s.Chain == "prune" {
			el = "none"
			fmt.Fprintf(p.out, "  A prune node keeps only recent blocks; every Electrum\n"+
				"  server of its own needs all of them: none or external.\n")
		} else {
			fmt.Fprintf(p.out, "  fulcrum and electrumx need every block (txindex).\n")
		}
		if s.Electrum, err = p.ask("electrum server", el); err != nil {
			return err
		}
		fmt.Fprintf(p.out, "\n  Bitcoin node: core-32 (the version this release tested),\n"+
			"  core-31 (an older tested line) or own (signature check, your risk).\n")
		if s.Bitcoin, err = p.ask("bitcoin node", "core-32"); err != nil {
			return err
		}
		fmt.Fprintf(p.out, "\n  Disk encryption: off, tpm, tpm-pin or passphrase.\n"+
			"  tpm unlocks by itself when this machine boots; tpm-pin and a\n"+
			"  passphrase also protect a stolen machine. A recovery key is made\n"+
			"  either way and shown once. tpm is the suggestion for cluster\n"+
			"  members: a machine waiting for a PIN does not rejoin by itself.\n")
		if s.Encrypt, err = p.ask("disk encryption", "off"); err != nil {
			return err
		}
		if s.Encrypt == "passphrase" {
			if s.EncryptPass, err = p.ask("passphrase for the disk", ""); err != nil {
				return err
			}
		}
		if s.Encrypt == "tpm-pin" {
			if s.EncryptPin, err = p.ask("PIN for the disk", ""); err != nil {
				return err
			}
		}
		if !s.NoCount {
			fmt.Fprintf(p.out, "\n  Once a day this node asks raijinhub.com through Tor whether there\n"+
				"  is a new version. It says which one it has and whether it is a\n"+
				"  cluster, nothing else: that is how we know how many use Raitaro.\n"+
				"  Without that it asks all the same, but is not counted.\n")
			yes, err := p.ask("say the version: yes or no", "yes")
			if err != nil {
				return err
			}
			s.NoCount = !strings.HasPrefix(strings.ToLower(yes), "y")
		}
	}
	if err := node.CheckSetup(&s); err != nil {
		return err
	}
	var reply api.SetupReply
	if err := client.Call("POST", "/setup", s, &reply); err != nil {
		return err
	}
	if reply.RecoveryKey != "" {
		fmt.Fprintf(p.out, "\n  The disk is encrypted (%s). Your recovery key -- write it\n"+
			"  down, it is shown only now:\n\n      %s\n\n"+
			"  The machine reboots into the encrypted system in a moment.\n",
			reply.Encrypt, reply.RecoveryKey)
		return nil
	}
	fmt.Fprintln(p.out, "\n  Set up. The node starts now; the wallet comes next: raitaro wallet")
	return nil
}

func wallet(p *prompt) error {
	var seed api.Seed
	if err := client.Call("POST", "/wallet/seed", nil, &seed); err != nil {
		return err
	}
	fmt.Fprintf(p.out, "\n  These %d words are your wallet. Write them on paper, in this order.\n"+
		"  They are shown only now.\n\n", len(seed.Words))
	rows := len(seed.Words) / 4
	for row := range rows {
		for col := range 4 {
			i := row + col*rows
			fmt.Fprintf(p.out, "  %2d %-11s", i+1, seed.Words[i])
		}
		fmt.Fprintln(p.out)
	}
	fmt.Fprintf(p.out, "\n  To check your notes, type words %s.\n\n", node.AskText(seed.Ask))
	for {
		var words []string
		for _, n := range seed.Ask {
			w, err := p.ask(fmt.Sprintf("Word %d", n), "")
			if err != nil {
				return err
			}
			words = append(words, w)
		}
		err := client.Call("POST", "/wallet/confirm", api.SeedConfirm{Words: words}, nil)
		if err == nil {
			break
		}
		fmt.Fprintln(p.out, "\n  "+err.Error()+"\n")
		if !strings.Contains(err.Error(), "do not match") {
			return err
		}
		time.Sleep(time.Second)
	}
	fmt.Fprintln(p.out, "\n  The wallet is ready.")
	return nil
}

// walletImport moves an lnd that ran with bbolt into this node. The folder is
// read by raitarod on this machine; the old lnd must be off for good.
func walletImport(args []string) error {
	var dir string
	off := false
	for _, a := range args {
		switch {
		case a == "--old-node-is-off":
			off = true
		case strings.HasPrefix(a, "-"):
			return fmt.Errorf("unknown option %s", a)
		case dir == "":
			dir = a
		default:
			return errors.New("usage: raitaro wallet import DIR --old-node-is-off")
		}
	}
	if dir == "" {
		return errors.New("usage: raitaro wallet import DIR --old-node-is-off")
	}
	if os.Geteuid() != 0 {
		return errors.New("run as root: sudo raitaro wallet import " + dir)
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	fmt.Println("  Moving the lnd in " + abs + " into this node. This takes a few minutes;")
	fmt.Println("  do not start the old lnd again, ever.")
	var out api.WalletImported
	if err := client.CallSlow("POST", "/wallet/import", api.WalletImport{Dir: abs, OldIsOff: off}, &out); err != nil {
		return err
	}
	fmt.Println("  Imported. lnd runs with node key " + out.Pubkey + ".")
	fmt.Println("  " + abs + " still holds the old databases: delete it once the channels are active here.")
	return nil
}

// walletFolder runs import-onion or remove-import on the folder of an import.
func walletFolder(what string, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: raitaro wallet %s DIR", what)
	}
	if os.Geteuid() != 0 {
		return fmt.Errorf("run as root: sudo raitaro wallet %s %s", what, args[0])
	}
	abs, err := filepath.Abs(args[0])
	if err != nil {
		return err
	}
	var out map[string]string
	if err := client.CallSlow("POST", "/wallet/"+what, api.WalletImport{Dir: abs}, &out); err != nil {
		return err
	}
	if what == "import-onion" {
		fmt.Println("  Tor serves the old onion address again: " + out["onion"])
	} else {
		fmt.Println("  Removed " + abs + ".")
	}
	return nil
}

// channelBackup writes lnd's channel.backup (or what Core Lightning has for it) to stdout, for backups off the
// machine: sudo raitaro wallet channel-backup > raitaro-channel.backup
func channelBackup() error {
	if os.Geteuid() != 0 {
		return errors.New("run as root: sudo raitaro wallet channel-backup > FILE")
	}
	s, err := client.Status()
	if err != nil {
		return err
	}
	if s.Setup == nil {
		return errors.New("the node is not set up")
	}
	file := "/data/lnd/data/chain/bitcoin/" + s.Setup.Network + "/channel.backup"
	if s.Setup.Lightning == "cln" {
		file = "/data/cln/" + strings.Replace(s.Setup.Network, "mainnet", "bitcoin", 1) + "/emergency.recover"
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("no channel backup yet: %w", err)
	}
	_, err = os.Stdout.Write(data)
	return err
}

// walletRestore asks for the 24 words (one line, or word by word) and sends
// them with the channel backup file, if one is given.
func walletRestore(p *prompt, args []string) error {
	if len(args) > 1 {
		return errors.New("usage: raitaro wallet restore [CHANNEL-BACKUP-FILE]")
	}
	var backup []byte
	if len(args) == 1 {
		var err error
		if backup, err = os.ReadFile(args[0]); err != nil {
			return err
		}
	}
	fmt.Fprintln(p.out, "\n  The words of the wallet (24 with lnd, 12 with Core Lightning), in order, separated by spaces.")
	if backup == nil {
		fmt.Fprintln(p.out, "  Without a channel backup only the on-chain funds come back; channel funds need it.")
	}
	line, err := p.ask("Words", "")
	if err != nil {
		return err
	}
	words := strings.Fields(line)
	if err := client.CallSlow("POST", "/wallet/restore", api.WalletRestore{Words: words, Backup: backup}, nil); err != nil {
		return err
	}
	fmt.Fprintln(p.out, "\n  Restored. The node now scans the chain for the wallet's funds; with the backup it")
	fmt.Fprintln(p.out, "  asks the former channel partners to close, and the channel funds come back on-chain.")
	return nil
}
