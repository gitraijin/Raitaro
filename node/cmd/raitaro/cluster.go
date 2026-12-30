package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"raitaro/internal/api"
	"raitaro/internal/client"
)

func cluster(args []string) error {
	cmd := "status"
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	st := styleFor(os.Stdout)
	switch cmd {
	case "status":
		s, err := client.Status()
		if err != nil {
			return err
		}
		if s.Cluster == nil {
			return errors.New("this is a single node; start a cluster with: raitaro cluster init")
		}
		for _, l := range clusterLines(s.Cluster, st) {
			fmt.Println("  " + l)
		}
		return nil
	case "init":
		if err := client.Call("POST", "/cluster/init", nil, nil); err != nil {
			return err
		}
		fmt.Println("  This is now the first machine of a cluster. Next: raitaro cluster invite")
		return nil
	case "invite":
		var i api.Invite
		if err := client.Call("POST", "/cluster/invite", nil, &i); err != nil {
			return err
		}
		fmt.Printf("  On the new machine, within %d minutes:\n\n  raitaro cluster join %s --chain prune --name NAME\n\n"+
			"  --chain is full, prune or witness. A cluster on mainnet also needs\n"+
			"  --accept-test-build: real bitcoin, small amounts. The code works once. Keep it to yourself:\n"+
			"  whoever uses it as full or prune gets the wallet's keys.\n", int(time.Until(time.Unix(i.Expires, 0)).Round(time.Minute).Minutes()), i.Code)
		return nil
	case "join":
		if len(args) == 0 || strings.HasPrefix(args[0], "-") {
			return errors.New("usage: raitaro cluster join CODE --chain full|prune|witness --name NAME")
		}
		j := api.Join{Code: args[0]}
		f := flag.NewFlagSet("join", flag.ContinueOnError)
		f.StringVar(&j.Setup.Chain, "chain", "", "full, prune or witness")
		f.StringVar(&j.Setup.Name, "name", "", "name of this machine")
		f.IntVar(&j.Setup.PruneGB, "prune-gb", 0, "GB of blocks a prune node keeps")
		f.BoolVar(&j.Setup.AcceptTestBuild, "accept-test-build", false, "confirm a cluster on mainnet: real bitcoin on a test build, small amounts")
		f.StringVar(&j.Setup.Encrypt, "encrypt", "", "disk encryption: off, tpm, tpm-pin or passphrase")
		f.StringVar(&j.Setup.EncryptPass, "encrypt-pass", "", "passphrase for an encrypted disk")
		f.StringVar(&j.Setup.EncryptPin, "encrypt-pin", "", "PIN for a tpm-pin encrypted disk")
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		if j.Setup.Chain == "" || j.Setup.Name == "" {
			return errors.New("--chain and --name are needed")
		}
		var reply api.SetupReply
		if err := client.Call("POST", "/cluster/join", j, &reply); err != nil {
			return err
		}
		if reply.RecoveryKey != "" {
			fmt.Printf("  The disk is encrypted (%s). Your recovery key -- write it\n"+
				"  down, it is shown only now:\n\n      %s\n\n"+
				"  The machine reboots into the encrypted system in a moment.\n",
				reply.Encrypt, reply.RecoveryKey)
			return nil
		}
		fmt.Println("  Joined. See: raitaro cluster")
		return nil
	case "switchover":
		t := api.Target{Name: strings.Join(args, " ")}
		if err := client.Call("POST", "/cluster/switchover", t, nil); err != nil {
			return err
		}
		fmt.Println("  Switched. Lightning starts on the other machine.")
		return nil
	case "remove":
		if len(args) == 0 {
			return errors.New("which machine? see: raitaro cluster")
		}
		return client.Call("POST", "/cluster/remove", api.Target{Name: strings.Join(args, " ")}, nil)
	case "vip":
		s, err := client.Status()
		if err != nil {
			return err
		}
		if s.Cluster == nil {
			return errors.New("this is a single node; start a cluster with: raitaro cluster init")
		}
		if len(args) == 0 {
			if s.Cluster.Vip == "" {
				fmt.Println("  No virtual IP yet. Set one: raitaro cluster vip 10.0.0.99")
			} else {
				fmt.Printf("  Virtual IP: %s -- it follows the active machine; wallets should use it.\n", s.Cluster.Vip)
			}
			return nil
		}
		addr := strings.Join(args, " ")
		if err := client.Call("POST", "/cluster/vip", api.Vip{Address: addr}, nil); err != nil {
			return err
		}
		if addr == "none" {
			fmt.Println("  The virtual IP is cleared.")
		} else {
			fmt.Printf("  The virtual IP is %s. It follows the active machine; wallets should use it.\n", addr)
		}
		return nil
	}
	return fmt.Errorf("unknown: cluster %s", cmd)
}
