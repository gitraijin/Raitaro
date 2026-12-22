// Package release is the description of one version of Raitaro: what a node looks
// at once a day, and what it checks everything against that it loads for an update.
//
// It is signed with the key that signs the boot images. The certificate for it is in
// the image, so a node with a test image takes only test releases and one with a
// real image only real ones. Where the files come from does not matter then.
package release

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
)

const (
	File    = "latest.json"
	SigFile = File + ".sig"
	prefix  = "raitaro-release-1\n" // a signature for this and nothing else
	maxFile = 8 << 30
)

type Release struct {
	Version string            `json:"version"`
	Time    int64             `json:"time"`
	Notes   map[string]string `json:"notes,omitempty"`  // language -> a few lines
	Files   []Part            `json:"files"`            // the system, its hashes and the boot image
	Images  []Part            `json:"images,omitempty"` // whole ones for a new machine: a disk, the installer
}

// Part is one file, packed with gzip. An image is not: it has no Raw and RawSum.
type Part struct {
	Name   string `json:"name"` // of the packed file, next to the list
	Size   int64  `json:"size"`
	Sum    string `json:"sum"`
	Raw    int64  `json:"raw,omitempty"` // unpacked
	RawSum string `json:"raw_sum,omitempty"`
}

var (
	versionRe = regexp.MustCompile(`^[0-9]{1,4}\.[0-9]{1,4}\.[0-9]{1,5}(-test)?$`)
	nameRe    = regexp.MustCompile(`^raitaro_[0-9A-Za-z._-]{1,100}\.gz$`)
	imageRe   = regexp.MustCompile(`^raitaro_[0-9]+\.[0-9]+\.[0-9]+(-test)?\.(qcow2|iso)$`)
	langRe    = regexp.MustCompile(`^[a-z]{2}$`)
)

const (
	rootEnd, verityEnd, bootEnd = ".root-x86-64.raw.gz", ".root-x86-64-verity.raw.gz", ".efi.gz"
)

func ends() []string { return []string{rootEnd, verityEnd, bootEnd} }

func (r *Release) part(end string) Part {
	i := slices.IndexFunc(r.Files, func(p Part) bool { return strings.HasSuffix(p.Name, end) })
	return r.Files[i] // parse made sure of it
}

func (r *Release) Root() Part   { return r.part(rootEnd) }
func (r *Release) Verity() Part { return r.part(verityEnd) }
func (r *Release) Boot() Part   { return r.part(bootEnd) }

// Size is what a node loads.
func (r *Release) Size() (n int64) {
	for _, p := range r.Files {
		n += p.Size
	}
	return n
}

func parse(list []byte) (*Release, error) {
	r := &Release{}
	if len(list) > 1<<16 || json.Unmarshal(list, r) != nil || !versionRe.MatchString(r.Version) || r.Time <= 0 || len(r.Files) != 3 {
		return nil, errors.New("this is not a release")
	}
	for _, end := range ends() {
		if n := len(slices.DeleteFunc(slices.Clone(r.Files), func(p Part) bool { return !strings.HasSuffix(p.Name, end) })); n != 1 {
			return nil, errors.New("the release needs one system, its hashes and one boot image")
		}
	}
	for _, p := range r.Files {
		if !nameRe.MatchString(p.Name) || strings.Contains(p.Name, "..") || p.Size <= 0 || p.Size > maxFile || p.Raw <= 0 || p.Raw > maxFile || !sum(p.Sum) || !sum(p.RawSum) {
			return nil, errors.New("the release has a bad file")
		}
	}
	for _, p := range r.Images {
		if !imageRe.MatchString(p.Name) || p.Size <= 0 || p.Size > maxFile || !sum(p.Sum) || p.Raw != 0 || p.RawSum != "" {
			return nil, errors.New("the release has a bad image")
		}
	}
	for lang, text := range r.Notes {
		if !langRe.MatchString(lang) || len(text) > 4000 {
			return nil, errors.New("the release has bad notes")
		}
	}
	return r, nil
}

func sum(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == sha256.Size && strings.ToLower(s) == s
}

func digest(list []byte) []byte {
	h := sha256.Sum256(append([]byte(prefix), list...))
	return h[:]
}

func Sign(r Release, key *rsa.PrivateKey) (list, sig []byte, err error) {
	if list, err = json.MarshalIndent(r, "", " "); err != nil {
		return nil, nil, err
	}
	if _, err := parse(list); err != nil {
		return nil, nil, err
	}
	raw, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest(list))
	return list, []byte(base64.StdEncoding.EncodeToString(raw) + "\n"), err
}

// Read checks a list against the certificate of the image.
func Read(list, sig []byte, key *rsa.PublicKey) (*Release, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sig)))
	if err != nil || rsa.VerifyPKCS1v15(key, crypto.SHA256, digest(list), raw) != nil {
		return nil, errors.New("the signature of the release is wrong")
	}
	return parse(list)
}

// Key is the one in a certificate. How long that one is valid says nothing: a node
// that was off for years must still find its way to the newest version.
func Key(path string) (*rsa.PublicKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	b, _ := pem.Decode(data)
	if b == nil {
		return nil, errors.New("no certificate in " + path)
	}
	c, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		return nil, err
	}
	key, ok := c.PublicKey.(*rsa.PublicKey)
	if !ok {
		return nil, errors.New("the certificate has no RSA key")
	}
	return key, nil
}

func PrivateKey(path string) (*rsa.PrivateKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	b, _ := pem.Decode(data)
	if b == nil {
		return nil, errors.New("no key in " + path)
	}
	if k, err := x509.ParsePKCS1PrivateKey(b.Bytes); err == nil {
		return k, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(b.Bytes)
	if err != nil {
		return nil, err
	}
	key, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("the key is not an RSA key")
	}
	return key, nil
}

// Sum of a stream, and how long it was.
func Sum(r io.Reader) (string, int64, error) {
	h := sha256.New()
	n, err := io.Copy(h, r)
	return hex.EncodeToString(h.Sum(nil)), n, err
}
