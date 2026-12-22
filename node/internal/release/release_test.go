package release

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"strings"
	"testing"
)

func sample() Release {
	s := strings.Repeat("ab", 32)
	return Release{Version: "0.4.0", Time: 5, Notes: map[string]string{"en": "Better."}, Files: []Part{
		{"raitaro_0.4.0.root-x86-64.raw.gz", 5, s, 9, s}, {"raitaro_0.4.0.root-x86-64-verity.raw.gz", 5, s, 9, s}, {"raitaro_0.4.0.efi.gz", 5, s, 9, s}},
		Images: []Part{{Name: "raitaro_0.4.0.iso", Size: 7, Sum: s}}}
}

func TestSignAndRead(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	list, sig, err := Sign(sample(), key)
	if err != nil {
		t.Fatal(err)
	}
	r, err := Read(list, sig, &key.PublicKey)
	if err != nil || r.Version != "0.4.0" || r.Boot().Name != "raitaro_0.4.0.efi.gz" || r.Size() != 15 {
		t.Fatal(r, err)
	}
	if _, err := Read(list, sig, &other.PublicKey); err == nil {
		t.Error("another key was taken")
	}
	if _, err := Read(bytes.Replace(list, []byte("0.4.0"), []byte("0.9.0"), 1), sig, &key.PublicKey); err == nil {
		t.Error("a changed list was taken")
	}
	for name, spoil := range map[string]func(*Release){
		"path": func(r *Release) { r.Files[0].Name = "raitaro_../../x.root-x86-64.raw.gz" }, "slash": func(r *Release) { r.Files[0].Name = "raitaro_a/b.root-x86-64.raw.gz" },
		"two": func(r *Release) { r.Files = r.Files[:2] }, "same": func(r *Release) { r.Files[1] = r.Files[0] },
		"sum": func(r *Release) { r.Files[2].Sum = "00" }, "version": func(r *Release) { r.Version = "1.0; rm" }, "huge": func(r *Release) { r.Files[0].Raw = 1 << 40 },
		"image": func(r *Release) { r.Images[0].Name = "raitaro_0.4.0.iso/../x" }, "image sum": func(r *Release) { r.Images[0].Sum = "" },
	} {
		r := sample()
		spoil(&r)
		if _, _, err := Sign(r, key); err == nil {
			t.Errorf("%s was signed", name)
		}
	}
}
