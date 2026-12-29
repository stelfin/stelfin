package config

import (
	"slices"
	"strings"
)

// KnownVariables is every environment variable Load reads, sorted. A test
// records the names Load actually looks up and fails if the two differ, so a
// new variable cannot be read without being listed here.
var KnownVariables = []string{
	"ANTHROPIC_API_KEY",
	"GCE_METADATA_HOST",
	"GOOGLE_APPLICATION_CREDENTIALS",
	"STELFIN_ANCHOR_COUNTRY",
	"STELFIN_ANCHOR_CURRENCY",
	"STELFIN_ANCHOR_DELIVERY_METHOD",
	"STELFIN_ANCHOR_DOMAIN",
	"STELFIN_ASSET_CODE",
	"STELFIN_ASSET_ISSUER",
	"STELFIN_BASE_URL",
	"STELFIN_CONFIRM_TOKEN_SECRET",
	"STELFIN_CONNECTOR_KEY",
	"STELFIN_CONTRACT_CALLS",
	"STELFIN_CROSSCHAIN_URL",
	"STELFIN_DATABASE_URL",
	"STELFIN_DECODER",
	"STELFIN_DECODER_API_KEY",
	"STELFIN_DECODER_BASE_URL",
	"STELFIN_DECODER_EFFORT",
	"STELFIN_DECODER_MODEL",
	"STELFIN_DISCORD_API_URL",
	"STELFIN_DISCORD_APPLICATION_ID",
	"STELFIN_DISCORD_BOT_TOKEN",
	"STELFIN_DISCORD_DEV_GUILD_ID",
	"STELFIN_DISCORD_PUBLIC_KEY",
	"STELFIN_GOOGLE_SERVICE_ACCOUNT",
	"STELFIN_GOOGLE_SERVICE_ACCOUNT_FILE",
	"STELFIN_HORIZON_URL",
	"STELFIN_HTTP_ADDR",
	"STELFIN_KMS_API_URL",
	"STELFIN_KMS_KEY",
	"STELFIN_MAINNET_ACK",
	"STELFIN_MAX_DAILY",
	"STELFIN_MAX_PAYMENT",
	"STELFIN_NETWORK",
	"STELFIN_OPERATOR_ADDRESS",
	"STELFIN_READONLY",
	"STELFIN_READONLY_FILE",
	"STELFIN_RELAY_SEED",
	"STELFIN_SANCTIONS_LIST",
	"STELFIN_SANCTIONS_MAX_AGE",
	"STELFIN_SHUTDOWN_GRACE",
	"STELFIN_SLACK_API_URL",
	"STELFIN_SLACK_BOT_TOKEN",
	"STELFIN_SLACK_SIGNING_SECRET",
	"STELFIN_SOROBAN_RPC_URL",
	"STELFIN_SOROBAN_START_LEDGER",
	"STELFIN_TELEGRAM_API_URL",
	"STELFIN_TELEGRAM_BOT_TOKEN",
	"STELFIN_TELEGRAM_POLL",
	"STELFIN_TELEGRAM_WEBHOOK_SECRET",
	"STELFIN_TREASURY_SEED",
	"STELFIN_WEBAUTH_SEED",
}

// variablePrefix marks the names this program owns. Anything else in the
// environment belongs to someone else and is never reported.
const variablePrefix = "STELFIN_"

// UnknownVariables returns every STELFIN_ name in environ (os.Environ form,
// "NAME=value") that Load does not read, sorted and without duplicates. A
// misspelt optional variable is otherwise silently ignored: STELFIN_MAX_DAILLY
// leaves a deployment with no daily ceiling at all.
func UnknownVariables(environ []string) []string {
	var unknown []string
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		if !strings.HasPrefix(name, variablePrefix) || slices.Contains(KnownVariables, name) {
			continue
		}
		unknown = append(unknown, name)
	}
	slices.Sort(unknown)
	return slices.Compact(unknown)
}

// maxSuggestionDistance is how far a name may be from a known one and still be
// read as a typo of it: a dropped, doubled or swapped letter or two.
const maxSuggestionDistance = 2

// ClosestVariable returns the known variable nearest to name when it is within
// an edit distance of two, for a "did you mean" hint. Ties go to the name that
// sorts first.
func ClosestVariable(name string) (string, bool) {
	best, bestDistance := "", maxSuggestionDistance+1
	for _, known := range KnownVariables {
		if d := editDistance(name, known); d < bestDistance {
			best, bestDistance = known, d
		}
	}
	return best, best != ""
}

// editDistance is the Levenshtein distance between a and b, counted in bytes;
// variable names are ASCII.
func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	curr := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		curr[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			curr[j] = min(prev[j]+1, curr[j-1]+1, prev[j-1]+cost)
		}
		prev, curr = curr, prev
	}
	return prev[len(b)]
}
