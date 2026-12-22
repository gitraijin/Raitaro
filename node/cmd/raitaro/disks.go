package main

import (
	"errors"
	"fmt"
	"strings"

	"raitaro/internal/api"
	"raitaro/internal/client"
)

const disksUsage = "usage: raitaro disks [create LEVEL DISK... | finish | copy | cancel | add DISK | replace OLD NEW]"

func disksCmd(args []string) error {
	if len(args) == 0 {
		return disksList()
	}
	r, action := api.StorageRequest{}, args[0]
	switch {
	case action == "create" && len(args) > 2:
		r.Level, r.Disks = args[1], args[2:]
	case action == "add" && len(args) == 2:
		r.Disks = args[1:]
	case action == "replace" && len(args) == 3:
		r.Old, r.Disks = args[1], args[2:]
	case (action == "finish" || action == "copy" || action == "cancel") && len(args) == 1:
	default:
		return errors.New(disksUsage)
	}
	for i, d := range r.Disks {
		r.Disks[i] = strings.TrimPrefix(d, "/dev/")
	}
	r.Old = strings.TrimPrefix(r.Old, "/dev/")
	var out api.StorageStarted
	if err := client.CallSlow("POST", "/storage/"+action, r, &out); err != nil {
		return err
	}
	if out.Recovery != "" {
		fmt.Printf("  The new disks are encrypted. Their recovery key, shown only now:\n\n    %s\n\n", out.Recovery)
	}
	fmt.Println("  Begun. How it goes: raitaro disks")
	return nil
}

func disksList() error {
	var list []api.Storage
	if err := client.CallSlow("GET", "/storage", nil, &list); err != nil {
		return err
	}
	for _, m := range list {
		if len(list) > 1 {
			fmt.Printf("  %s\n", m.Name)
		}
		for _, d := range m.Disks {
			use := map[string]string{"": "free"}[d.Use] + d.Use
			if d.Use == "" && d.Old != "" {
				use += ", holds " + d.Old
			}
			fmt.Printf("  %-10s %8.1f GB  %-8s %-24s %s\n", d.Name, float64(d.Size)/1e9, d.Health, d.Model, use)
		}
		if p := m.Pool; p != nil {
			fmt.Printf("  pool       %s of %d disks, %s", p.Level, p.Disks, p.State)
			if p.Missing > 0 {
				fmt.Printf(", %d missing", p.Missing)
			}
			if p.Doing != "" {
				fmt.Printf(", %s %.1f %%", p.Doing, p.Progress*100)
			}
			fmt.Println()
		}
		if j := m.Job; j != nil {
			fmt.Printf("  now        %s", j.Phase)
			if j.Progress >= 0 && j.Phase != "ready" {
				fmt.Printf(" %.0f %%", j.Progress*100)
			}
			if j.Phase == "ready" {
				fmt.Print(": raitaro disks finish restarts with the new disks")
			}
			if j.Error != "" {
				fmt.Printf(", failed: %s", j.Error)
			}
			fmt.Println()
		}
	}
	return nil
}
