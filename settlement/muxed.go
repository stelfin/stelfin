package settlement

import "github.com/stellar/go-stellar-sdk/strkey"

// Muxed addresses.
//
// An M… address is a G… account and a number. The network pays the account and
// carries the number along, which is how an exchange with one account tells its
// customers' deposits apart. So the two halves are used differently: the
// envelope has to carry the whole address, or the deposit reaches the exchange
// and nobody's balance, and everything that asks something about the account —
// does it exist, does it hold a trustline, is it on the payee list — has to ask
// about the G… address, because the network knows no other.

// ValidDestination reports whether a payment can be addressed to this: a G…
// account, or a muxed M… address belonging to one.
func ValidDestination(address string) bool {
	return strkey.IsValidEd25519PublicKey(address) || strkey.IsValidMuxedAccountEd25519PublicKey(address)
}

// AccountOf returns the account an address belongs to: the G… account under a
// muxed address, and anything else exactly as it was given.
//
// Something that is no address at all also comes back as it was, so a caller
// comparing the result matches nothing with it.
func AccountOf(address string) string {
	if account, ok := muxedAccount(address); ok {
		return account
	}
	return address
}

// muxedAccount returns the account under a muxed address. ok is false for
// anything that is not one.
func muxedAccount(address string) (account string, ok bool) {
	muxed, err := strkey.DecodeMuxedAccount(address)
	if err != nil {
		return "", false
	}
	account, err = muxed.AccountID()
	return account, err == nil
}
