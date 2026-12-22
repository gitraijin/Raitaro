package main

// raitaro update make: what a build left in image/out becomes a release that nodes
// can find. It needs no node. The key is the one that signed the boot image.

import (
	"compress/gzip"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"raitaro/internal/release"
)

func releaseMake(args []string) error {
	if len(args) < 2 || strings.HasPrefix(args[0], "-") || strings.HasPrefix(args[1], "-") {
		return errors.New(updateUsage)
	}
	from, out := args[0], args[1] // FROM: .../out/raitaro_0.4.0, without the ending
	f := flag.NewFlagSet("make", flag.ContinueOnError)
	keyFile := f.String("key", "", "")
	notes := f.String("notes", "", "")
	if f.Parse(args[2:]) != nil || *keyFile == "" || f.NArg() > 0 {
		return errors.New(updateUsage)
	}
	m := regexp.MustCompile(`^raitaro_([0-9]+\.[0-9]+\.[0-9]+)(-test)?$`).FindStringSubmatch(filepath.Base(from))
	if m == nil {
		return errors.New("IMAGES must be like out/raitaro_0.4.0, without an ending")
	}
	key, err := release.PrivateKey(*keyFile)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	r := release.Release{Version: m[1], Time: time.Now().Unix(), Notes: map[string]string{}}
	for _, end := range []string{".root-x86-64.raw", ".root-x86-64-verity.raw", ".efi"} {
		p, err := packPart(from+end, out)
		if err != nil {
			return err
		}
		fmt.Printf("  %s, %d MB\n", p.Name, p.Size/1e6)
		r.Files = append(r.Files, p)
	}
	for _, end := range []string{".qcow2", ".iso"} { // for new machines, if they were built
		p, err := copyPart(from+end, out)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		fmt.Printf("  %s, %d MB\n", p.Name, p.Size/1e6)
		r.Images = append(r.Images, p)
	}
	if *notes != "" { // en.txt, de.txt, ...
		names, _ := filepath.Glob(filepath.Join(*notes, "??.txt"))
		for _, name := range names {
			text, err := os.ReadFile(name)
			if err != nil {
				return err
			}
			r.Notes[strings.TrimSuffix(filepath.Base(name), ".txt")] = strings.TrimSpace(string(text))
		}
	}
	list, sig, err := release.Sign(r, key)
	if err != nil {
		return err
	}
	// The list last: a node that asks in between still finds the old one whole.
	if err := os.WriteFile(filepath.Join(out, release.SigFile), sig, 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(out, release.File), list, 0o644)
}

func packPart(from, out string) (p release.Part, err error) {
	in, err := os.Open(from)
	if err != nil {
		return p, err
	}
	defer in.Close()
	p.Name = filepath.Base(from) + ".gz"
	to, err := os.Create(filepath.Join(out, p.Name))
	if err != nil {
		return p, err
	}
	defer to.Close()
	z, _ := gzip.NewWriterLevel(to, 6)
	if p.RawSum, p.Raw, err = release.Sum(io.TeeReader(in, z)); err != nil {
		return p, err
	}
	if err := z.Close(); err != nil {
		return p, err
	}
	if _, err := to.Seek(0, io.SeekStart); err != nil {
		return p, err
	}
	p.Sum, p.Size, err = release.Sum(to)
	return p, err
}

func copyPart(from, out string) (p release.Part, err error) {
	in, err := os.Open(from)
	if err != nil {
		return p, err
	}
	defer in.Close()
	p.Name = filepath.Base(from)
	to, err := os.Create(filepath.Join(out, p.Name))
	if err != nil {
		return p, err
	}
	defer to.Close()
	if p.Sum, p.Size, err = release.Sum(io.TeeReader(in, to)); err != nil {
		return p, err
	}
	return p, to.Close()
}
