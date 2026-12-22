package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"raitaro/internal/api"
	"raitaro/internal/client"
	"raitaro/internal/pack"
)

const storeUsage = "usage: raitaro store [add URL#KEY | remove ID | refresh | make DIR OUT --name NAME --key FILE]"

func storeCmd(args []string) error {
	if len(args) > 0 && args[0] == "make" {
		return storeMake(args[1:])
	}
	switch {
	case len(args) == 0:
		var list []api.Store
		if err := client.Call("GET", "/stores", nil, &list); err != nil {
			return err
		}
		if len(list) == 0 {
			fmt.Println("  No other stores.")
		}
		for _, s := range list {
			fmt.Printf("  %s  %s  %s\n    %s\n", s.ID, s.Name, s.URL, strings.Join(s.Apps, ", "))
			if s.Error != "" {
				fmt.Printf("    failed: %s\n", s.Error)
			}
		}
		return nil
	case args[0] == "add" && len(args) == 2:
		var s api.Store
		if err := client.CallSlow("POST", "/stores/look", api.StoreRequest{URL: args[1]}, &s); err != nil {
			return err
		}
		if !strings.Contains(args[1], "#") {
			fmt.Printf("  %s, %d apps, key %s\n  Compare the key with the one its publisher shows, then:\n    raitaro store add '%s'\n", s.Name, len(s.Apps), s.Key, s.URL)
			return nil
		}
		return client.CallSlow("POST", "/stores/add", api.StoreRequest{URL: s.URL}, nil)
	case args[0] == "remove" && len(args) == 2:
		return client.CallSlow("POST", "/stores/remove", api.StoreRequest{ID: args[1]}, nil)
	case args[0] == "refresh" && len(args) == 1:
		return client.CallSlow("POST", "/stores/refresh", struct{}{}, nil)
	}
	return errors.New(storeUsage)
}

// storeMake needs no node: it runs wherever the apps are written.
func storeMake(args []string) error {
	if len(args) < 2 || strings.HasPrefix(args[0], "-") || strings.HasPrefix(args[1], "-") {
		return errors.New(storeUsage)
	}
	dir, out := args[0], args[1]
	f := flag.NewFlagSet("make", flag.ContinueOnError)
	name := f.String("name", "", "")
	keyFile := f.String("key", "", "")
	if f.Parse(args[2:]) != nil || *name == "" || *keyFile == "" || f.NArg() > 0 {
		return errors.New(storeUsage)
	}
	key, err := storeKey(*keyFile)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	s := pack.Store{Name: *name, Time: time.Now().Unix()}
	for _, e := range entries {
		if _, err := os.Stat(filepath.Join(dir, e.Name(), "app.yml")); err != nil {
			continue
		}
		p, err := pack.ReadDir(filepath.Join(dir, e.Name()))
		if err != nil {
			return fmt.Errorf("%s: %w", e.Name(), err)
		}
		a := pack.StoreApp{ID: p.Manifest.ID, Name: p.Manifest.Name, Version: p.Manifest.Version, Sum: p.Sum()}
		if err := os.WriteFile(filepath.Join(out, a.File()), p.Tar(), 0o644); err != nil {
			return err
		}
		s.Apps = append(s.Apps, a)
		fmt.Printf("  %-20s %s\n", a.ID, a.Version)
	}
	if len(s.Apps) == 0 {
		return fmt.Errorf("no apps in %s", dir)
	}
	list, sig, err := pack.SignStore(s, key)
	if err != nil {
		return err
	}
	if err := errors.Join(os.WriteFile(filepath.Join(out, pack.StoreFile), list, 0o644), os.WriteFile(filepath.Join(out, pack.StoreFile+".sig"), sig, 0o644)); err != nil {
		return err
	}
	r, err := pack.ReadStore(list, sig, "")
	if err != nil {
		return err
	}
	fmt.Printf("\n  %d apps. Put %s onto a web server and give people its address with the key:\n    https://YOUR-SERVER/FOLDER#%s\n  Keep %s safe: who has it can give your users new versions.\n", len(s.Apps), out, r.Key, *keyFile)
	return nil
}

func storeKey(file string) (ed25519.PrivateKey, error) {
	data, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		_, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		fmt.Printf("  a new key in %s\n", file)
		return key, os.WriteFile(file, []byte(hex.EncodeToString(key.Seed())+"\n"), 0o600)
	}
	if err != nil {
		return nil, err
	}
	seed, err := hex.DecodeString(strings.TrimSpace(string(data)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("%s is no key of a store", file)
	}
	return ed25519.NewKeyFromSeed(seed), nil
}
