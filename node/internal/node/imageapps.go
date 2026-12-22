package node

// Newer versions of the apps that are part of the image (BTCPay, ThunderHub, ...). An
// update of Raitaro brings new ones along, but what is installed stays as it is until
// somebody takes the newer one, as with the apps of the store (packages.go).

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"raitaro/internal/api"
)

const versionsEnv = "/usr/lib/raitaro/versions.env"

// imageSum names what the image has of an app: its files, and the versions it takes
// from versions.env. The manifest counts by its version only: ports and texts work
// without setting the app up again.
func imageSum(dir, versions string) string {
	h, text := sha256.New(), []byte{}
	err := filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name, _ := filepath.Rel(dir, path)
		if e.IsDir() {
			if name == "test" {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(name, ".md") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if name == "app.yml" {
			data = []byte(manifestValue(data, "version"))
		}
		fmt.Fprintf(h, "%s %d\n", name, len(data))
		h.Write(data)
		text = append(text, data...)
		return nil
	})
	if err != nil {
		return ""
	}
	pins, _ := os.ReadFile(versions)
	for s := bufio.NewScanner(bytes.NewReader(pins)); s.Scan(); {
		name, _, ok := strings.Cut(s.Text(), "=")
		if ok && envNameRe.MatchString(name) && regexp.MustCompile(`\b`+name+`\b`).Match(text) {
			fmt.Fprintln(h, s.Text())
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

var envNameRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

func ownImageSum(id string) string { return imageSum(filepath.Join(appsDir, id), versionsEnv) }

func imageMark(id string) string { return filepath.Join(appConfigRoot, id, "image") }

// MarkImageApp notes with what an app of the image was set up.
func MarkImageApp(id string) error {
	manifest, err := os.ReadFile(filepath.Join(appsDir, id, "app.yml"))
	if err != nil {
		return err
	}
	_, err = WriteFile(imageMark(id), []byte(ownImageSum(id)+" "+manifestValue(manifest, "version")+"\n"), 0o600, 0, 0)
	return err
}

// markedSum is "" for an app set up before there were marks.
func markedSum(id string) (sum, version string) {
	data, _ := os.ReadFile(imageMark(id))
	sum, version, _ = strings.Cut(strings.TrimSpace(string(data)), " ")
	return sum, version
}

// appSum names what is installed, of the image or added.
func appSum(id string) string {
	if isPackage(id) {
		return installedSum(id)
	}
	sum, _ := markedSum(id)
	return sum
}

// offerImageApps says what is running and what is newer.
func offerImageApps(list []api.App) {
	for i := range list {
		a := &list[i]
		if !a.Installed {
			continue
		}
		if sum, version := markedSum(a.ID); sum != ownImageSum(a.ID) {
			a.Update, a.Version = a.Version, cmpOr(version, "?")
		}
	}
}
