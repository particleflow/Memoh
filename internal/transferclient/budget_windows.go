//go:build windows

package transferclient

import "encoding/json"

func publicationLocator(identity, revision string, version int, budget int64) []byte {
	raw, _ := json.Marshal(struct {
		Version  int    `json:"version"`
		Identity string `json:"identity"`
		Revision string `json:"revision"`
		Bytes    int64  `json:"bytes"`
		Receipts int    `json:"receipts"`
	}{version, identity, revision, budget, publicationReceipts})
	return raw
}
