package api

import (
	"encoding/base64"
	"errors"
	"strconv"

	"github.com/stellar/go-stellar-sdk/txnbuild"
)

var errMemo = errors.New("unusable memo")

// parseAnchorMemo reads a SEP-24 memo. Nothing is truncated or guessed: a
// payment under the wrong memo is money the anchor cannot match to anybody.
func parseAnchorMemo(kind, value string) (txnbuild.Memo, error) {
	switch kind {
	case "text":
		if value == "" || len(value) > 28 {
			return nil, errMemo
		}
		return txnbuild.MemoText(value), nil
	case "id":
		n, err := strconv.ParseUint(value, 10, 64)
		if err != nil {
			return nil, errMemo
		}
		return txnbuild.MemoID(n), nil
	case "hash":
		raw, err := base64.StdEncoding.DecodeString(value)
		if err != nil || len(raw) != 32 {
			return nil, errMemo
		}
		var h txnbuild.MemoHash
		copy(h[:], raw)
		return h, nil
	}
	return nil, errMemo
}
