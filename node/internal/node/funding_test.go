package node

import (
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"
)

// A PSBT of one input, with or without a signature in it.
func onePSBT(field string) string {
	tx := "0200000001" + strings.Repeat("11", 32) + "00000000" + "00" + "ffffffff" + "01" + "1027000000000000" + "00" + "00000000"
	return "70736274ff" + "0100" + hex.EncodeToString([]byte{byte(len(tx) / 2)}) + tx + "00" + field + "00" + "00"
}

func TestReadPSBT(t *testing.T) {
	signed := onePSBT("0108" + "02aabb")
	raw, id, err := readPSBT(" " + signed[:20] + "\n" + signed[20:])
	if err != nil || len(id) != 64 {
		t.Fatal(id, err)
	}
	if _, same, err := readPSBT(base64.StdEncoding.EncodeToString(raw)); err != nil || same != id {
		t.Error("base64:", same, err)
	}
	if _, _, err := readPSBT(onePSBT("0103" + "0401000000")); err != errUnsigned {
		t.Error("unsigned:", err)
	}
	for _, bad := range []string{"", "hello", "0200000001", signed[:len(signed)-6], signed[:40], "70736274ff", "70736274ffff" + strings.Repeat("ff", 8)} {
		if _, _, err := readPSBT(bad); err != errNoPSBT {
			t.Errorf("%.20s: %v", bad, err)
		}
	}
}

// From Bitcoin Core 32 (regtest): it writes the newer format, lnd reads the older one.
func TestNewerPSBT(t *testing.T) {
	const core, want = "cHNidP8BAgQCAAAAAQMEAAAAAAEEAQIBBQECAfsEAgAAAAABAIMCAAAAAQAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA/////wJSAP7///8CAPIFKgEAAAAWABRzPoS9JPP4t0dtomfmKT2ttM8AAQAAAAAAAAAAJmokqiGp7eL2HD9x0d79P6mZ36NpU3VcaQaJeZlitIvr2DaXToz5AQAAAAEBHwDyBSoBAAAAFgAUcz6EvSTz+LdHbaJn5ik9rbTPAAEBCGsCRzBEAiBSGidUC1yXaDOjznX/X5KLVhCv1xfw1j1s+BPSZAalmQIgJkABlv/VCOQRwwqCjVL4/iCuBrVvTTC5aMOSWf+cixMBIQIFyYwEpjwkbNjkw5yGiDcKkl0MU2XPsAyky8hSbPMYWwEOIO+/L2Sya5gVpNz3oUuUaVYG4plYhHLRXstsQ4yVi0PAAQ8EAAAAAAEQBP3///8AAQCDAgAAAAEAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAP////8CUQD+////AgDyBSoBAAAAFgAUcz6EvSTz+LdHbaJn5ik9rbTPAAEAAAAAAAAAACZqJKohqe3i9hw/cdHe/T+pmd+jaVN1XGkGiXmZYrSL69g2l06M+QAAAAABAR8A8gUqAQAAABYAFHM+hL0k8/i3R22iZ+YpPa20zwABAQhrAkcwRAIgf8luooz1GjAsVell8soPmUCk7hwwpAIAEOgxiJbXM/ICIFkjX4o5AOGC7QWTz2n0/idkuYcPk5xYwGBuW5WNuIUgASECBcmMBKY8JGzY5MOchog3CpJdDFNlz7AMpMvIUmzzGFsBDiDHeCh91Hq3wNbNoqclTX7PuCJvs/Wy6YqO8nctZk9pTwEPBAAAAAABEAT9////ACICA7rhedNOFBMQM+vg4qdWeIYKHjbK7Z98TGxRxzicctpwGBO2wElUAACAAQAAgAAAAIABAAAAAAAAAAEDCKBfPe4AAAAAAQQWABSiM7kV72bIAF8dSseUb72kq0IHDgAiAgPJyRunQEmavMW5qDN785WQ6lZXa6K6T4K33h/3INfpnhgTtsBJVAAAgAEAAIAAAACAAAAAAAEAAAABAwjAgs5lAQAAAAEEFgAUEzVp8FWnPdHH4edIKKTVd7T+ZCgA", "19c462eea3ee0716a04ea5992d1ec040b9b8f334b56dfd369ddcb1f2eb52ed92"
	raw, id, err := readPSBT(core)
	if err != nil || id != want {
		t.Fatal(id, err)
	}
	r := &psbtReader{rest: raw[5:]}
	if g := r.fields(); g.get(0) == nil || g.get(0xfb) != nil {
		t.Error("it is still the newer format")
	}
	if _, same, err := readPSBT(hex.EncodeToString(raw)); err != nil || same != want {
		t.Error("read again:", same, err)
	}
}
