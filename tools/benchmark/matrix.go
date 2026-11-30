// Copyright 2026 atframework
//
// The test matrices: the crypto x compression combinations and the payload sizes of the
// single-pair baseline and of the multi-node interconnect, with the names of their result
// directories.

package main

import (
	"fmt"
	"strconv"
	"strings"
)

// combo is one crypto x compression configuration of a matrix.
type combo struct {
	Crypto      string `json:"crypto"`
	Compression string `json:"compression"`
}

func (c combo) key() string {
	return c.Crypto + "|" + c.Compression
}

// dirName is the result directory of the combination for one payload size, for example
// "aes-128-gcm__zstd__1024".
func (c combo) dirName(size int) string {
	return c.Crypto + "__" + c.Compression + "__" + strconv.Itoa(size)
}

// label names the combination in tables and chart legends.
func (c combo) label() string {
	switch {
	case c.Compression == compressionNone:
		return c.Crypto
	case c.Crypto == cryptoNone:
		return c.Compression
	default:
		return c.Compression + " + " + c.Crypto
	}
}

var (
	// pairSizes are the payload sizes of the single-pair baseline, in bytes.
	pairSizes = []int{200, 1024, 8192, 65536, 307200}
	// multinodeSizes are the payload sizes of the multi-node interconnect, in bytes.
	multinodeSizes = []int{200, 256, 1024, 8192, 32768, 307200}
	// pairCryptos are the ciphers of the crypto dimension, without compression.
	pairCryptos = []string{"aes-128-gcm", "aes-192-gcm", "aes-256-gcm", "chacha20", "chacha20-poly1305-ietf"}
	// combinedCryptos are the ciphers that are combined with every compression algorithm.
	combinedCryptos = []string{"aes-128-gcm", "aes-256-gcm", "chacha20-poly1305-ietf"}
)

// singlePairCombos lists the 22 configurations of the single-pair baseline: the crypto
// dimension (none and five ciphers), the compression dimension (four algorithms) and the twelve
// combinations of both. The compression level is left out: the Go data path always compresses
// with the balanced level, so levels would not tell apart.
func singlePairCombos() []combo {
	combos := []combo{{cryptoNone, compressionNone}}
	for _, cipher := range pairCryptos {
		combos = append(combos, combo{cipher, compressionNone})
	}
	for _, algorithm := range compressionNames {
		combos = append(combos, combo{cryptoNone, algorithm})
	}
	for _, algorithm := range compressionNames {
		for _, cipher := range combinedCryptos {
			combos = append(combos, combo{cipher, algorithm})
		}
	}
	return combos
}

// multinodeCombos lists the 20 configurations of the multi-node interconnect: the baseline,
// four compression algorithms, three ciphers and their twelve combinations.
func multinodeCombos() []combo {
	combos := []combo{{cryptoNone, compressionNone}}
	for _, algorithm := range compressionNames {
		combos = append(combos, combo{cryptoNone, algorithm})
	}
	for _, cipher := range combinedCryptos {
		combos = append(combos, combo{cipher, compressionNone})
	}
	for _, algorithm := range compressionNames {
		for _, cipher := range combinedCryptos {
			combos = append(combos, combo{cipher, algorithm})
		}
	}
	return combos
}

// selectCombos returns the combinations a filter names. "all" selects every one; otherwise the
// filter is a comma separated list of "crypto|compression" keys, such as "none|none,aes-128-gcm|zstd".
func selectCombos(spec string, all []combo) ([]combo, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" || spec == "all" {
		return all, nil
	}
	byKey := make(map[string]combo, len(all))
	for _, c := range all {
		byKey[c.key()] = c
	}
	var selected []combo
	for _, field := range strings.Split(spec, ",") {
		key := strings.TrimSpace(field)
		c, ok := byKey[key]
		if !ok {
			return nil, fmt.Errorf("unknown combination %q", key)
		}
		selected = append(selected, c)
	}
	return selected, nil
}

// parseComboSpec parses one "crypto|compression" key of a result directory or a filter.
func parseComboSpec(spec string) (combo, bool) {
	cipher, compression, found := strings.Cut(spec, "|")
	if !found {
		return combo{}, false
	}
	return combo{Crypto: cipher, Compression: compression}, true
}
