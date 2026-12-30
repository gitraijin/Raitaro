package node

// Core Lightning checks each channel of other people in the block that made it. A
// prune node no longer has those blocks, and asking peers for them one by one takes
// weeks: until then it knows no way to anybody and cannot pay. So the image brings
// a map of the network, made on a full node (image/netmap.sh). Core Lightning takes
// it as its own; what is newer it learns and checks itself. A wrong map can make
// payments fail, but it cannot take money.

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
)

const (
	clnMapFile = "/usr/share/raitaro/network-map.gz"
	clnMapMark = "network-map" // which map was put in, next to the gossip_store
	clnMapMax  = 512 << 20
)

// clnMapWanted: only where the old blocks are missing, and there is one map only.
func clnMapWanted(network, chain string) bool { return network == "mainnet" && chain == "prune" }

// readClnMap unpacks the map; without one in the image both are empty.
func readClnMap(file string) (id string, data []byte, err error) {
	packed, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	z, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		return "", nil, err
	}
	data, err = io.ReadAll(io.LimitReader(z, clnMapMax+1))
	if err == nil && (len(data) < 1000 || len(data) > clnMapMax) {
		err = errors.New("its size is not right")
	}
	return fmt.Sprintf("%x", sha256.Sum256(packed)), data, err
}

// putClnMap gives Core Lightning the map of this image, each one once. Only
// while it is not running. The node also works without: no reason not to start.
func putClnMap(network, chain string) {
	if !clnMapWanted(network, chain) {
		return
	}
	if info, err := os.Stat(clnMapFile); err != nil || info.Size() == 0 {
		return
	}
	id, data, err := readClnMap(clnMapFile)
	if err == nil {
		old, _ := os.ReadFile(filepath.Join(clnHome(network), clnMapMark))
		if strings.TrimSpace(string(old)) == id {
			return
		}
		if err = writeClnFile(network, "gossip_store", data); err == nil {
			err = writeClnFile(network, clnMapMark, []byte(id+"\n"))
		}
	}
	if err != nil {
		log.Printf("the map of the Lightning network: %v", err)
		return
	}
	log.Printf("Core Lightning gets the map of the Lightning network, %d MB", len(data)>>20)
}
