// raitaro is the command line of a Raitaro node, and its console screen.
package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"raitaro/internal/api"
	"raitaro/internal/client"
)

var version = "dev"

const usage = `raitaro [command]

  status [--json]           what the node is doing (default)
  setup                     first setup, asks what it needs
  setup --chain full|prune [--prune-gb 50] [--name NAME] [--network signet|mainnet] [--lightning lnd|cln]
                            mainnet needs --accept-test-build: real bitcoin, small amounts
  wallet                    create the Lightning wallet, shows the seed once
  wallet import DIR --old-node-is-off
                            take over an lnd that ran with bbolt (its lnddir
                            in DIR): same node, channels and funds (root)
  wallet restore [BACKUP]   bring a lost wallet back from its words and the
                            last channel.backup (channels close, funds return)
  wallet remove-import DIR  delete that folder once the wallet runs here (root)
  wallet import-onion DIR   take the old onion address from it (root)
  wallet channel-backup     the current channel.backup to stdout (root)
  secret set NAME           store a secret from stdin: tailscale-auth-key,
                            loki-url (root)
  secret show NAME          thunderhub-password, rtl-password, loki-url (root)
  connect [invoice|readonly] lndconnect links for a wallet, tailnet and Tor
                            (root; default admin = full access; --host ADDR
                            puts another address in the tailnet link)
  pair                      QR code to go on in a browser or on the phone
  unpair                    sign out all browsers
  disks                     the disks, how they are and where the data is
  disks create single|raid1|raid5|raid6|raid10 DISK...
                            move the data onto these (all on them is erased)
  disks finish|copy|cancel  change over with a restart; go on copying; give it up
  disks add DISK            a mirror, more room, or the place of a failed one
  disks replace OLD NEW     swap a disk while everything runs
  backup                    where the backups go and how the last ones went
  backup add disk|sftp|smb|s3|rest ...
                            a place for them; "raitaro backup help" shows how
  backup run|list|verify|restore|remove|key
                            restore TARGET APP brings the data of an app back
  store                     app stores of other people, and what they offer
  store add URL#KEY | remove ID | refresh
  store make DIR OUT --name NAME --key FILE
                            make a store of your own from a folder of apps;
                            OUT goes onto any web server (docs/apps.md)
  notify [npub NPUB|url URL|off|test]
                            messages when something is wrong: encrypted over
                            Nostr, or as a POST (ntfy and the like)
  signin                    the ways into the desktop, and who is signed in
  signin reset              forget password, authenticator and signer apps;
                            the code of "raitaro pair" is left
  cluster                   the machines of this cluster
  cluster init              make this node the first of a cluster
  cluster invite            code for one new machine
  cluster join CODE --chain full|prune|witness --name NAME [--prune-gb 50]
                            a cluster on mainnet needs --accept-test-build
                            run this on the new machine
  cluster switchover [NAME] make another machine the active one
  cluster remove NAME       take a (broken) machine out for good
  cluster vip [ADDR]        the virtual IP that follows the active machine
  update DIRECTORY          install a new system from its artifacts; the
                            machine reboots into it, --status shows how far
  ssh-key add "KEY"         allow an ssh key (user raitaro)
  use bitcoin core-31       change a choice later; its limits come with it
  use lightning cln         (bitcoin: core-32, core-31, own)
  use electrum electrs      (lightning: lnd, cln)
                            (electrum: fulcrum, electrs, electrumx, none, external)
  use alias TEXT|off        lnd's alias, when it should differ from the name
  use external-ip IP:PORT,..|none
                            addresses lnd announces (port 9735 forwarded here)
  use lnd-rest ZONES|off    open lnd REST (8080) to tailnet and/or lan
  use min-channel SATS|off  smallest channel peers may open (500k, 1m, ...)
  use keysend on|off        take payments without an invoice (keysend, AMP)
  use watchtower ZONES|off  run lnd's watchtower (9911) for other nodes
  logs SERVICE [LINES]      bitcoind, lnd, cln, postgres, etcd, tor, raitarod
  app list|install|start|stop|restart|remove|status|logs|update|dump <id>
                            run an app as a container (docs/apps.md)
  app place <id> follow|MACHINE...
                            cluster: it moves with the active machine, or
                            stays on the machines you name
  app check DIR             is this folder a valid app package?
  app add DIR|FILE|-        put somebody's app into this node's store (root)
  app drop <id>             take it out of the store again (root)
  nwc new|list|show|budget|revoke|log
                            Nostr Wallet Connect links (app nwc)
  btc ...                   bitcoin-cli (root)
  ln ...                    lncli (root)
  console                   the screen shown on the machine itself
  version
`

func main() {
	args := os.Args[1:]
	cmd := "status"
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	if err := run(cmd, args); err != nil {
		fmt.Fprintln(os.Stderr, "raitaro:", err)
		os.Exit(1)
	}
}

func run(cmd string, args []string) error {
	switch cmd {
	case "status":
		s, err := client.Status()
		if err != nil {
			return err
		}
		if len(args) > 0 && args[0] == "--json" {
			e := json.NewEncoder(os.Stdout)
			e.SetIndent("", "  ")
			return e.Encode(s)
		}
		st := styleFor(os.Stdout)
		fmt.Println(st.title("  RAITARO") + st.dim("  "+s.Version) + "\n")
		for _, l := range statusLines(s, st) {
			fmt.Println("  " + l)
		}
		return nil
	case "setup":
		return setup(args, newPrompt(os.Stdin, os.Stdout))
	case "wallet":
		if len(args) > 0 {
			switch args[0] {
			case "import":
				return walletImport(args[1:])
			case "import-onion", "remove-import":
				return walletFolder(args[0], args[1:])
			case "channel-backup":
				return channelBackup()
			case "restore":
				return walletRestore(newPrompt(os.Stdin, os.Stdout), args[1:])
			}
		}
		return wallet(newPrompt(os.Stdin, os.Stdout))
	case "secret":
		return secretCmd(args)
	case "connect":
		return connect(args)
	case "pair":
		s, err := client.Status()
		if err != nil {
			return err
		}
		var p api.Pairing
		if err := client.Call("POST", "/pairing?fresh=1", nil, &p); err != nil {
			return err
		}
		for _, l := range pairingLines(s, p, styleFor(os.Stdout)) {
			fmt.Println(l)
		}
		return nil
	case "unpair":
		return client.Call("DELETE", "/sessions", nil, nil)
	case "store":
		return storeCmd(args)
	case "notify":
		return notifyCmd(args)
	case "backup":
		return backupCmd(args)
	case "disks":
		return disksCmd(args)
	case "signin":
		if len(args) == 1 && args[0] == "reset" {
			return client.Call("DELETE", "/signin", nil, nil)
		}
		if len(args) > 0 {
			return errors.New("usage: raitaro signin [reset]")
		}
		var s api.SignIn
		if err := client.Call("GET", "/signin", nil, &s); err != nil {
			return err
		}
		onOff := map[bool]string{true: "on", false: "off"}
		fmt.Printf("  password      %s\n  authenticator %s\n  terminal      %s\n", onOff[s.Password], onOff[s.TOTP], onOff[s.Terminal])
		for _, x := range s.Signers {
			fmt.Printf("  signer app    %s %s\n", x.Name, x.Npub)
		}
		for _, x := range s.Sessions {
			fmt.Printf("  signed in     %s, since %s\n", cmp.Or(x.Device, "a browser"), time.Unix(x.Created, 0).Format("2006-01-02 15:04"))
		}
		return nil
	case "update":
		return updateCmd(args)
	case "cluster":
		return cluster(args)
	case "ssh-key":
		if len(args) < 2 || args[0] != "add" {
			return errors.New(`usage: raitaro ssh-key add "ssh-ed25519 AAAA... name"`)
		}
		return client.Call("POST", "/ssh-key", api.SSHKey{Key: strings.Join(args[1:], " ")}, nil)
	case "use":
		if len(args) < 2 {
			return errors.New("usage: raitaro use bitcoin core-31 | lightning cln | electrum electrs | alias <text|off> | external-ip <ip:port,...|none> | lnd-rest <tailnet|lan,tailnet|off> | min-channel <sats|off> | keysend <on|off> | watchtower <tailnet|lan,tailnet|off>")
		}
		what, value := args[0], strings.Join(args[1:], " ")
		var out api.Used
		if err := client.Call("POST", "/use", api.Use{What: what, Value: value}, &out); err != nil {
			return err
		}
		fmt.Printf("  %s is now %s.\n", what, value)
		for _, w := range out.Warnings {
			fmt.Println("  " + w)
		}
		return nil
	case "logs":
		if len(args) == 0 {
			return errors.New("which service? bitcoind, lnd, postgres, tor, raitarod")
		}
		lines := 100
		if len(args) > 1 {
			lines, _ = strconv.Atoi(args[1])
		}
		var out struct{ Text string }
		if err := client.Call("GET", fmt.Sprintf("/logs/%s?lines=%d", args[0], lines), nil, &out); err != nil {
			return err
		}
		_, err := io.WriteString(os.Stdout, out.Text)
		return err
	case "app":
		return appCmd(args)
	case "nwc":
		return nwcCmd(args)
	case "btc":
		return become("/usr/bin/bitcoin-cli", append([]string{"-conf=/data/raitaro/secrets/bitcoin-cli.conf"}, args...))
	case "ln":
		s, err := client.Status()
		if err != nil {
			return err
		}
		if s.Setup == nil {
			return errors.New("the node is not set up yet")
		}
		if s.Setup.Lightning == "cln" {
			return become("/usr/bin/lightning-cli", append([]string{"--lightning-dir=/data/cln", "--network=" + strings.Replace(s.Setup.Network, "mainnet", "bitcoin", 1)}, args...))
		}
		return become("/usr/bin/lncli", append([]string{"--lnddir=/data/lnd", "--network=" + s.Setup.Network}, args...))
	case "console":
		return console()
	case "version", "--version":
		fmt.Println(version)
		return nil
	case "help", "-h", "--help":
		fmt.Print(usage)
		return nil
	}
	return fmt.Errorf("unknown command %q, see: raitaro help", cmd)
}

// become replaces this process, so exit codes and pipes work as usual.
func become(path string, args []string) error {
	if os.Geteuid() != 0 {
		return errors.New("run this with sudo")
	}
	return syscall.Exec(path, append([]string{path}, args...), os.Environ())
}
