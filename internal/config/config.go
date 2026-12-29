// Package config loads stelfin's configuration from the environment.
//
// Every secret is required and has no default. A payments server that starts
// with a placeholder signing key or a development treasury is worse than one
// that refuses to start: the failure is silent, and
// the first sign of it is money in the wrong place. Missing values are
// collected and reported together so a fresh deployment is fixed in one pass
// rather than one restart per variable.
package config

import (
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/stellar/go-stellar-sdk/network"

	"github.com/stelfin/stelfin/internal/money"
	"github.com/stellar/go-stellar-sdk/strkey"
)

// Config is the whole runtime configuration.
type Config struct {
	// HTTPAddr is the listen address, e.g. ":8080".
	HTTPAddr string
	// BaseURL is the public origin the confirmation page is served from.
	BaseURL string
	// DatabaseURL is the Postgres connection string.
	DatabaseURL string

	// NetworkPassphrase selects testnet or mainnet.
	NetworkPassphrase string
	// HorizonURL is the Horizon instance to use.
	HorizonURL string
	// SorobanRPCURL is the Soroban RPC endpoint.
	//
	// Optional. Without it a deployment serves everything else and refuses
	// contract calls with a message that says why, which is the honest state
	// for one that has not been pointed at an RPC — rather than failing to
	// start over a capability nobody has asked for yet.
	SorobanRPCURL string
	// SorobanStartLedger is where event ingestion begins when it has no cursor.
	//
	// No default, and deliberately so. An RPC keeps a bounded window of events,
	// so "start at the beginning" is not a thing it can serve — and adopting
	// whatever it still holds would silently skip everything before that.
	// Choosing the ledger is how an operator says which history they accept
	// having missed.
	SorobanStartLedger uint32

	// TreasurySeed is the treasury's secret seed. See the warning on Load.
	TreasurySeed string

	// SanctionsList is a file of addresses no payment may go to. Empty means
	// screening is off. SanctionsMaxAge is how old the file may be before
	// payments stop; zero is any age.
	SanctionsList   string
	SanctionsMaxAge time.Duration
	// AnchorDomain is the home domain of the anchor that pays bank accounts.
	// Empty means payouts are not offered.
	AnchorDomain string
	// AnchorCurrency is what bank accounts are paid in, as SEP-38 names it.
	// Required with AnchorDomain; the other two are passed to the quote.
	AnchorCurrency, AnchorDeliveryMethod, AnchorCountry string
	// KMSKey names a Cloud KMS key version that signs as the operator instead
	// of TreasurySeed. Exactly one of the two is set.
	KMSKey string
	// OperatorAddress is the account the KMS key signs for, when it is not the
	// key's own — after a rotation. Optional.
	OperatorAddress string
	// KMSAPIURL, GoogleCredentialsFile and GCEMetadataHost say how to reach the
	// service and as whom. All optional.
	KMSAPIURL             string
	GoogleCredentialsFile string
	GCEMetadataHost       string

	// WebAuthSeed signs SEP-10 challenges.
	//
	// Optional: without it a deployment simply cannot link addresses, and says
	// so, rather than refusing to start.
	//
	// It must be a different key from the treasury, and that is checked. It
	// signs arbitrary attacker-chosen challenge material and controls nothing,
	// which is the only reason it is acceptable for it to live in the process
	// at all — txnbuild.BuildChallengeTx takes a seed rather than a signing
	// function, so this is the one key here that cannot go behind a remote
	// signer. Pointing it at the treasury would put the key that pays for
	// everything in exactly that position.
	WebAuthSeed string

	// RelaySeed is the key of the account that sends the contract calls nobody
	// has to sign for: creating a treasury contract, and carrying out a
	// proposal its members have already passed.
	//
	// Optional. Left empty, the treasury key does it, which is the same key
	// that already pays every fee. A separate one is worth having on a busy
	// deployment for one reason: an account has one sequence number, and
	// carrying out a proposal while a wallet is being set up would otherwise
	// have the two take turns. The contract gives this account no authority
	// either way, so what a leaked relay key costs is the fee money in it.
	RelaySeed string

	// CrosschainURL is where crosschain/helper answers, which prices and
	// encodes payments to other chains with Xebra's SDK.
	//
	// Optional. Left empty, no treasury here can be given an address on another
	// chain to pay. What the helper says is checked, so reaching it proves
	// nothing about it, but it should still be reachable from here alone.
	CrosschainURL string

	// AssetCode and AssetIssuer identify the asset users transact in.
	AssetCode   string
	AssetIssuer string

	// TelegramBotToken and TelegramWebhookSecret configure the Telegram
	// transport. Optional, and required together: a deployment with neither
	// simply serves no Telegram webhook, which is a legitimate state while the
	// transports are being built out.
	//
	// The secret is held to the same length bar as ConfirmTokenSecret because
	// Telegram does not sign its deliveries — it echoes this value in a header,
	// so it is the only thing authenticating them.
	TelegramBotToken      string
	TelegramWebhookSecret string
	// TelegramAPIURL overrides the Bot API root. Optional; empty means
	// Telegram's own.
	//
	// Telegram publishes its Bot API server for self-hosting, and a deployment
	// that runs one points here. The bot token is part of every request path,
	// so this is held to https unless it is this machine — the same bar as the
	// base URL, for the same reason.
	TelegramAPIURL string
	// TelegramPoll switches the Telegram transport from webhooks to getUpdates
	// long polling so a contributor can try a throwaway bot locally without a
	// tunnel. Development aid only: refused on the public network and refused
	// whenever STELFIN_BASE_URL configures a webhook URL.
	TelegramPoll bool

	// SlackSigningSecret and SlackBotToken configure the Slack transport.
	// Optional, and required together.
	SlackSigningSecret string
	SlackBotToken      string
	// SlackAPIURL overrides Slack's Web API root, for a proxy or a test.
	SlackAPIURL string
	// DiscordPublicKey, DiscordBotToken and DiscordApplicationID configure the
	// Discord transport. Optional, and required together.
	//
	// Unlike Telegram, the public key is not a secret and not a bearer: it
	// verifies an Ed25519 signature over each delivery, so a leaked copy lets
	// nobody forge one. The bot token is a credential and the application id is
	// public.
	DiscordPublicKey     string
	DiscordBotToken      string
	DiscordApplicationID string

	// ConfirmTokenSecret signs confirmation links. At least 32 bytes.
	ConfirmTokenSecret []byte

	// AnthropicAPIKey authenticates the decoder. Empty lets the SDK resolve
	// credentials itself, which is the right default when running under a
	// configured profile.
	AnthropicAPIKey string
	// DecoderEffort tunes how hard the model works. Empty uses the API default.
	DecoderEffort string

	// Decoder says what reads a sentence: "anthropic", "openai" for any
	// provider that speaks the OpenAI chat-completions format, or "grammar"
	// for no model at all. Empty chooses by which key is present; see
	// DecoderKind.
	Decoder string
	// DecoderBaseURL is the compatible provider's API root, up to and
	// including the version: https://api.groq.com/openai/v1, for example.
	// Empty means OpenAI's own. Held to https unless it is this machine,
	// because the API key is sent to it.
	DecoderBaseURL string
	// DecoderAPIKey authenticates to the compatible provider.
	DecoderAPIKey string
	// DecoderModel is the model id, as the provider names it. Required for a
	// compatible provider, since no default is right for more than one of
	// them; optional for Anthropic, where it overrides the built-in choice.
	DecoderModel string

	// ShutdownGrace bounds how long in-flight work has to finish.
	ShutdownGrace time.Duration

	// DiscordAPIURL overrides Discord's REST root. Optional, and for a proxy an
	// operator runs or a test: Discord offers nothing to self-host. Held to
	// https unless it is this machine, because the bot token is sent to it.
	DiscordAPIURL string
	// DiscordDevGuildID registers Discord slash commands only to this guild
	// instead of globally, so a contributor iterating on command definitions
	// in a private test server does not overwrite the bot's global commands.
	// Optional, and a development aid only: must be a Discord snowflake (digits
	// only) and is refused on the public network.
	DiscordDevGuildID string

	// ReadOnly is the deployment-wide kill switch. Everything that reads keeps
	// working; nothing new is built and nothing is submitted to the network.
	//
	// An environment variable rather than something in the database, on
	// purpose: the moment it is needed is the moment the database, or whatever
	// writes to it, may be the thing that is not trusted.
	ReadOnly bool
	// ReadOnlyFile is the same switch without a restart: while a file exists
	// at this path, nothing is built or submitted. Looked for on every write.
	ReadOnlyFile string

	// MaxPayment and MaxDaily are this deployment's own ceilings on treasury
	// proposals, in whole units of the asset, across every workspace. Empty
	// means none. Required on the public network: a deployment handling real
	// money with no ceiling of its own is relying on every workspace to have
	// set one.
	MaxPayment string
	MaxDaily   string

	// ConnectorKey seals what a workspace's connectors need kept: where each
	// one is and the token it is reached with. Thirty-two bytes, hex. Optional:
	// without it no MCP server or webhook can be registered.
	//
	// Losing it loses every sealed endpoint and credential, and changing it
	// does the same. That is the right failure: they are re-entered on a page
	// by the people who know them, and re-entering one ends its grant.
	ConnectorKey []byte
	// GoogleServiceAccount is a Google service-account key, as the JSON Google
	// issues. Optional: without it there is no Sheets connector. One account
	// for the deployment; a workspace shares a spreadsheet with its address,
	// as a viewer.
	GoogleServiceAccount []byte

	// ContractCalls turns on calling allowed third-party contracts from a
	// treasury. Off unless set: a contract call moves money in ways the spend
	// ceilings cannot see, so a deployment relying on them must opt in.
	ContractCalls bool

	// MainnetAck is the operator saying, in so many words, that this
	// deployment is meant to handle real funds. See validate.
	MainnetAck string
}

// MainnetAcknowledgement is what STELFIN_MAINNET_ACK has to say, exactly.
//
// A sentence and not a boolean. "true" is what a variable gets set to by
// someone copying a block of configuration from a staging environment; nobody
// types this by accident.
const MainnetAcknowledgement = "this deployment moves real funds"

// Load reads configuration from the environment.
//
// TreasurySeed is read from an environment variable, which is the weakest
// acceptable option and only appropriate for testnet. On mainnet set KMSKey
// instead, so the operator's key is never materialised in the process.
func Load() (*Config, error) { return load(os.Getenv) }

// load is Load with the environment lookup passed in, so a test can record
// every name it reads and hold KnownVariables to exactly that set.
func load(getenv func(string) string) (*Config, error) {
	var missing []string
	req := func(key string) string {
		v := strings.TrimSpace(getenv(key))
		if v == "" {
			missing = append(missing, key)
		}
		return v
	}
	opt := func(key, fallback string) string {
		if v := strings.TrimSpace(getenv(key)); v != "" {
			return v
		}
		return fallback
	}
	// A ledger sequence that will not parse is a misconfiguration, not a
	// reason to fall back: silently starting from zero would skip history the
	// operator meant to include.
	optLedger := func(key string) uint32 {
		v := strings.TrimSpace(getenv(key))
		if v == "" {
			return 0
		}
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil {
			missing = append(missing, key+" (must be a ledger sequence)")
			return 0
		}
		return uint32(n)
	}

	c := &Config{
		HTTPAddr:    opt("STELFIN_HTTP_ADDR", ":8080"),
		BaseURL:     req("STELFIN_BASE_URL"),
		DatabaseURL: req("STELFIN_DATABASE_URL"),
		HorizonURL:  opt("STELFIN_HORIZON_URL", defaultTestnetHorizon),
		// No default. A default would point a mainnet deployment at whatever
		// endpoint happened to be written here, and an RPC decides what a
		// contract call is simulated against.
		SorobanRPCURL:      strings.TrimSpace(getenv("STELFIN_SOROBAN_RPC_URL")),
		SorobanStartLedger: optLedger("STELFIN_SOROBAN_START_LEDGER"),
		TreasurySeed:       strings.TrimSpace(getenv("STELFIN_TREASURY_SEED")),
		KMSKey:             strings.TrimSpace(getenv("STELFIN_KMS_KEY")),
		OperatorAddress:    strings.TrimSpace(getenv("STELFIN_OPERATOR_ADDRESS")),
		KMSAPIURL:          strings.TrimSpace(getenv("STELFIN_KMS_API_URL")),

		GoogleCredentialsFile: strings.TrimSpace(getenv("GOOGLE_APPLICATION_CREDENTIALS")),
		GCEMetadataHost:       strings.TrimSpace(getenv("GCE_METADATA_HOST")),

		WebAuthSeed: strings.TrimSpace(getenv("STELFIN_WEBAUTH_SEED")),
		RelaySeed:   strings.TrimSpace(getenv("STELFIN_RELAY_SEED")),

		CrosschainURL: strings.TrimSpace(getenv("STELFIN_CROSSCHAIN_URL")),

		AssetCode:   opt("STELFIN_ASSET_CODE", "USDC"),
		AssetIssuer: req("STELFIN_ASSET_ISSUER"),

		TelegramBotToken:      strings.TrimSpace(getenv("STELFIN_TELEGRAM_BOT_TOKEN")),
		TelegramWebhookSecret: strings.TrimSpace(getenv("STELFIN_TELEGRAM_WEBHOOK_SECRET")),
		TelegramAPIURL:        strings.TrimSpace(getenv("STELFIN_TELEGRAM_API_URL")),

		SlackSigningSecret:   strings.TrimSpace(getenv("STELFIN_SLACK_SIGNING_SECRET")),
		SlackBotToken:        strings.TrimSpace(getenv("STELFIN_SLACK_BOT_TOKEN")),
		SlackAPIURL:          strings.TrimSpace(getenv("STELFIN_SLACK_API_URL")),
		DiscordPublicKey:     strings.TrimSpace(getenv("STELFIN_DISCORD_PUBLIC_KEY")),
		DiscordBotToken:      strings.TrimSpace(getenv("STELFIN_DISCORD_BOT_TOKEN")),
		DiscordApplicationID: strings.TrimSpace(getenv("STELFIN_DISCORD_APPLICATION_ID")),
		ConfirmTokenSecret:   []byte(req("STELFIN_CONFIRM_TOKEN_SECRET")),
		AnthropicAPIKey:      getenv("ANTHROPIC_API_KEY"),
		DecoderEffort:        getenv("STELFIN_DECODER_EFFORT"),
		Decoder:              strings.ToLower(strings.TrimSpace(getenv("STELFIN_DECODER"))),
		DecoderBaseURL:       strings.TrimSpace(getenv("STELFIN_DECODER_BASE_URL")),
		DecoderAPIKey:        strings.TrimSpace(getenv("STELFIN_DECODER_API_KEY")),
		DecoderModel:         strings.TrimSpace(getenv("STELFIN_DECODER_MODEL")),

		DiscordAPIURL:     strings.TrimSpace(getenv("STELFIN_DISCORD_API_URL")),
		DiscordDevGuildID: strings.TrimSpace(getenv("STELFIN_DISCORD_DEV_GUILD_ID")),
		ReadOnlyFile:      strings.TrimSpace(getenv("STELFIN_READONLY_FILE")),
		MaxPayment:        strings.TrimSpace(getenv("STELFIN_MAX_PAYMENT")),
		MaxDaily:          strings.TrimSpace(getenv("STELFIN_MAX_DAILY")),
		MainnetAck:        strings.TrimSpace(getenv("STELFIN_MAINNET_ACK")),
	}

	if raw := strings.TrimSpace(getenv("STELFIN_CONNECTOR_KEY")); raw != "" {
		key, err := hex.DecodeString(raw)
		if err != nil || len(key) != 32 {
			return nil, errors.New(
				"config: STELFIN_CONNECTOR_KEY must be 32 bytes, hex-encoded — openssl rand -hex 32")
		}
		c.ConnectorKey = key
	}
	// The key itself, or a file holding it. A file is what a secret manager
	// mounts; the variable is what a platform's dashboard takes.
	switch inline, path := strings.TrimSpace(getenv("STELFIN_GOOGLE_SERVICE_ACCOUNT")),
		strings.TrimSpace(getenv("STELFIN_GOOGLE_SERVICE_ACCOUNT_FILE")); {
	case inline != "" && path != "":
		return nil, errors.New(
			"config: set STELFIN_GOOGLE_SERVICE_ACCOUNT or STELFIN_GOOGLE_SERVICE_ACCOUNT_FILE, not both")
	case inline != "":
		c.GoogleServiceAccount = []byte(inline)
	case path != "":
		key, err := os.ReadFile(path)
		if err != nil {
			// The path, and nothing of what was or was not in it.
			return nil, fmt.Errorf("config: STELFIN_GOOGLE_SERVICE_ACCOUNT_FILE: cannot read %s", path)
		}
		c.GoogleServiceAccount = key
	}

	switch strings.ToLower(strings.TrimSpace(getenv("STELFIN_CONTRACT_CALLS"))) {
	case "", "0", "false", "off", "no":
	case "1", "true", "on", "yes":
		c.ContractCalls = true
	default:
		return nil, errors.New("config: STELFIN_CONTRACT_CALLS must be true or false")
	}

	// Parsed strictly. A kill switch that read "ture" as off would be off on
	// the one day somebody was typing in a hurry.
	switch strings.ToLower(strings.TrimSpace(getenv("STELFIN_READONLY"))) {
	case "", "0", "false", "off", "no":
	case "1", "true", "on", "yes":
		c.ReadOnly = true
	default:
		return nil, errors.New("config: STELFIN_READONLY must be true or false")
	}

	switch strings.ToLower(strings.TrimSpace(getenv("STELFIN_TELEGRAM_POLL"))) {
	case "", "0", "false", "off", "no":
	case "1", "true", "on", "yes":
		c.TelegramPoll = true
	default:
		return nil, errors.New("config: STELFIN_TELEGRAM_POLL must be true or false")
	}

	switch strings.ToLower(opt("STELFIN_NETWORK", "testnet")) {
	case "testnet":
		c.NetworkPassphrase = network.TestNetworkPassphrase
	case "public", "mainnet":
		c.NetworkPassphrase = network.PublicNetworkPassphrase
	default:
		return nil, errors.New("config: STELFIN_NETWORK must be testnet or public")
	}

	c.SanctionsList = strings.TrimSpace(getenv("STELFIN_SANCTIONS_LIST"))
	maxAge, err := time.ParseDuration(opt("STELFIN_SANCTIONS_MAX_AGE", "168h"))
	if err != nil || maxAge < 0 {
		return nil, errors.New("config: STELFIN_SANCTIONS_MAX_AGE must be a duration like 168h, or 0")
	}
	c.SanctionsMaxAge = maxAge
	c.AnchorDomain = strings.TrimSpace(getenv("STELFIN_ANCHOR_DOMAIN"))
	c.AnchorCurrency = strings.TrimSpace(getenv("STELFIN_ANCHOR_CURRENCY"))
	c.AnchorDeliveryMethod = strings.TrimSpace(getenv("STELFIN_ANCHOR_DELIVERY_METHOD"))
	c.AnchorCountry = strings.TrimSpace(getenv("STELFIN_ANCHOR_COUNTRY"))
	if c.AnchorDomain != "" && c.AnchorCurrency == "" {
		return nil, errors.New("config: STELFIN_ANCHOR_DOMAIN needs STELFIN_ANCHOR_CURRENCY, like iso4217:USD")
	}

	grace, err := time.ParseDuration(opt("STELFIN_SHUTDOWN_GRACE", "20s"))
	if err != nil {
		return nil, fmt.Errorf("config: STELFIN_SHUTDOWN_GRACE: %w", err)
	}
	c.ShutdownGrace = grace

	if strings.TrimSpace(getenv("STELFIN_TREASURY_SEED")) == "" &&
		strings.TrimSpace(getenv("STELFIN_KMS_KEY")) == "" {
		missing = append(missing, "STELFIN_TREASURY_SEED or STELFIN_KMS_KEY")
	}
	if len(missing) > 0 {
		// All of them at once: a deployment is fixed in one pass rather than
		// one restart per variable.
		return nil, fmt.Errorf("config: missing required variables: %s", strings.Join(missing, ", "))
	}
	if err := c.validate(); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Config) validate() error {
	if len(c.ConfirmTokenSecret) < 32 {
		return fmt.Errorf(
			"config: STELFIN_CONFIRM_TOKEN_SECRET is %d bytes, want at least 32 — "+
				"this signs the links that authorise payments", len(c.ConfirmTokenSecret))
	}
	if c.TelegramPoll {
		if c.IsMainnet() {
			return errors.New(
				"config: STELFIN_TELEGRAM_POLL is a local development aid and is refused on the public network")
		}
		if c.TelegramBotToken == "" {
			return errors.New(
				"config: STELFIN_TELEGRAM_POLL requires STELFIN_TELEGRAM_BOT_TOKEN")
		}
		if hasWebhookBaseURL(c.BaseURL) {
			return errors.New(
				"config: STELFIN_TELEGRAM_POLL cannot be used with an https STELFIN_BASE_URL " +
					"(webhook mode) — Telegram does not allow getUpdates while a webhook is configured")
		}
	} else if (c.TelegramBotToken == "") != (c.TelegramWebhookSecret == "") {
		return errors.New(
			"config: STELFIN_TELEGRAM_BOT_TOKEN and STELFIN_TELEGRAM_WEBHOOK_SECRET " +
				"must be set together — a bot with no webhook secret cannot " +
				"authenticate a delivery at all")
	}
	if n := len(c.TelegramWebhookSecret); n > 0 && n < telegramMinSecretLength {
		return fmt.Errorf(
			"config: STELFIN_TELEGRAM_WEBHOOK_SECRET is %d characters, want at least %d — "+
				"Telegram does not sign deliveries, so this secret is the only thing "+
				"authenticating them", n, telegramMinSecretLength)
	}
	if (c.HasTelegram() || c.HasDiscord() || c.HasSlack()) && !c.HasWebAuth() {
		// Optional on a deployment nobody can reach, where the signing pages
		// are all there is. Not optional once somebody can: linking a wallet
		// and proving a treasury both need it, every payment needs a treasury,
		// and a bot that can be spoken to and can finish nothing is worse than
		// one that will not start, because only the second gets fixed.
		return errors.New(
			"config: STELFIN_WEBAUTH_SEED is required once a chat platform is configured — " +
				"without it nobody can link a wallet or prove a treasury, so nothing the bot " +
				"offers can be finished. Generate a key for it that is not the treasury's")
	}
	if c.TelegramAPIURL != "" && !secureOrLocal(c.TelegramAPIURL) {
		return errors.New(
			"config: STELFIN_TELEGRAM_API_URL must be https — the bot token is " +
				"part of every request sent to it")
	}
	if c.DiscordAPIURL != "" && !secureOrLocal(c.DiscordAPIURL) {
		return errors.New(
			"config: STELFIN_DISCORD_API_URL must be https — the bot token is sent to it")
	}
	if c.DiscordDevGuildID != "" {
		if c.IsMainnet() {
			return errors.New(
				"config: STELFIN_DISCORD_DEV_GUILD_ID is a development aid and is refused on the public network")
		}
		if !isSnowflake(c.DiscordDevGuildID) {
			return errors.New(
				"config: STELFIN_DISCORD_DEV_GUILD_ID must be a Discord snowflake — digits only")
		}
	}
	for name, value := range map[string]string{
		"STELFIN_MAX_PAYMENT": c.MaxPayment, "STELFIN_MAX_DAILY": c.MaxDaily,
	} {
		if value == "" {
			continue
		}
		if n, err := money.Parse(value); err != nil || n <= 0 {
			return fmt.Errorf("config: %s must be a positive amount, like 25000", name)
		}
	}
	if c.IsMainnet() {
		// The settled decision this implements: an operator key read from the
		// environment does not start against the public network unless the
		// operator has said, deliberately, that it should.
		if c.TreasurySeed != "" && c.MainnetAck != MainnetAcknowledgement {
			return fmt.Errorf(
				"config: STELFIN_NETWORK is public, and this deployment's operator key is "+
					"read from the environment. Set STELFIN_MAINNET_ACK to %q to start anyway",
				MainnetAcknowledgement)
		}
		if c.MaxPayment == "" || c.MaxDaily == "" {
			return errors.New(
				"config: on the public network STELFIN_MAX_PAYMENT and STELFIN_MAX_DAILY " +
					"are required — a classic multisig has no contract to enforce a limit, " +
					"so the deployment's own ceilings are the only ones guaranteed to exist")
		}
		if c.HorizonURL == defaultTestnetHorizon {
			return errors.New(
				"config: STELFIN_NETWORK is public and STELFIN_HORIZON_URL is still the " +
					"testnet default; set it to a public-network Horizon")
		}
	}
	if (c.SlackSigningSecret == "") != (c.SlackBotToken == "") {
		return errors.New(
			"config: STELFIN_SLACK_SIGNING_SECRET and STELFIN_SLACK_BOT_TOKEN must be set together")
	}
	if c.SlackAPIURL != "" && !secureOrLocal(c.SlackAPIURL) {
		return errors.New(
			"config: STELFIN_SLACK_API_URL must be https — the bot token is sent to it")
	}
	discord := []string{c.DiscordPublicKey, c.DiscordBotToken, c.DiscordApplicationID}
	set := 0
	for _, v := range discord {
		if v != "" {
			set++
		}
	}
	if set != 0 && set != len(discord) {
		return errors.New(
			"config: STELFIN_DISCORD_PUBLIC_KEY, STELFIN_DISCORD_BOT_TOKEN and " +
				"STELFIN_DISCORD_APPLICATION_ID must be set together")
	}
	if c.DiscordPublicKey != "" {
		// Checked here rather than only at transport construction, so a
		// mistyped key is a configuration error at boot instead of a silent
		// endpoint that refuses every delivery.
		key, err := hex.DecodeString(c.DiscordPublicKey)
		if err != nil || len(key) != ed25519.PublicKeySize {
			return fmt.Errorf(
				"config: STELFIN_DISCORD_PUBLIC_KEY must be %d hex-encoded bytes",
				ed25519.PublicKeySize)
		}
	}
	switch {
	case c.TreasurySeed == "" && c.KMSKey == "":
		return errors.New("config: set STELFIN_TREASURY_SEED or STELFIN_KMS_KEY")
	case c.TreasurySeed != "" && c.KMSKey != "":
		return errors.New(
			"config: STELFIN_TREASURY_SEED and STELFIN_KMS_KEY are both set; the operator has one key")
	case c.TreasurySeed != "" && !strkey.IsValidEd25519SecretSeed(c.TreasurySeed):
		return errors.New("config: STELFIN_TREASURY_SEED is not a valid Stellar secret seed")
	case c.OperatorAddress != "" && c.KMSKey == "":
		return errors.New("config: STELFIN_OPERATOR_ADDRESS only applies with STELFIN_KMS_KEY")
	case c.OperatorAddress != "" && !strkey.IsValidEd25519PublicKey(c.OperatorAddress):
		return errors.New("config: STELFIN_OPERATOR_ADDRESS is not a valid Stellar address")
	case c.KMSAPIURL != "" && !secureOrLocal(c.KMSAPIURL):
		return errors.New("config: STELFIN_KMS_API_URL must be https — an access token is sent to it")
	}
	if c.WebAuthSeed != "" {
		if !strkey.IsValidEd25519SecretSeed(c.WebAuthSeed) {
			return errors.New("config: STELFIN_WEBAUTH_SEED is not a valid Stellar secret seed")
		}
		if c.TreasurySeed != "" && c.WebAuthSeed == c.TreasurySeed {
			return errors.New(
				"config: STELFIN_WEBAUTH_SEED must not be the treasury key — it signs " +
					"attacker-chosen material and is the one key here that cannot go " +
					"behind a remote signer")
		}
	}
	if c.RelaySeed != "" {
		if !strkey.IsValidEd25519SecretSeed(c.RelaySeed) {
			return errors.New("config: STELFIN_RELAY_SEED is not a valid Stellar secret seed")
		}
		if c.RelaySeed == c.WebAuthSeed {
			return errors.New(
				"config: STELFIN_RELAY_SEED must not be the web-auth key — that one signs " +
					"attacker-chosen material, and this one's account holds fee money")
		}
	}
	if !strkey.IsValidEd25519PublicKey(c.AssetIssuer) {
		return errors.New("config: STELFIN_ASSET_ISSUER is not a valid Stellar address")
	}
	if !secureOrLocal(c.BaseURL) {
		return errors.New(
			"config: STELFIN_BASE_URL must be https — confirmation links carry payment authority")
	}
	switch c.DecoderEffort {
	case "", "low", "medium", "high", "xhigh", "max":
	default:
		return fmt.Errorf("config: STELFIN_DECODER_EFFORT %q is not a known effort level", c.DecoderEffort)
	}

	switch c.Decoder {
	case "", DecoderAnthropic, DecoderOpenAI, DecoderGrammar:
	default:
		return fmt.Errorf("config: STELFIN_DECODER %q is not one of %s, %s, %s",
			c.Decoder, DecoderAnthropic, DecoderOpenAI, DecoderGrammar)
	}
	if c.DecoderKind() == DecoderOpenAI {
		// Both, and said together: a provider configured with a key and no
		// model would start, read nothing, and say so only when somebody
		// first wrote a sentence.
		if c.DecoderAPIKey == "" || c.DecoderModel == "" {
			return errors.New(
				"config: a compatible decoder needs STELFIN_DECODER_API_KEY and " +
					"STELFIN_DECODER_MODEL — there is no default model that is right " +
					"for more than one provider")
		}
		if c.DecoderBaseURL != "" && !secureOrLocal(c.DecoderBaseURL) {
			return errors.New(
				"config: STELFIN_DECODER_BASE_URL must be https — the API key is sent to it")
		}
	}
	return nil
}

// What can read a sentence.
const (
	// DecoderAnthropic is the Anthropic API.
	DecoderAnthropic = "anthropic"
	// DecoderOpenAI is any provider speaking the OpenAI chat-completions
	// format: OpenAI, Groq, OpenRouter, a self-hosted server.
	DecoderOpenAI = "openai"
	// DecoderGrammar is no model: only "send <amount> to <who>" is read.
	DecoderGrammar = "grammar"
)

// DecoderKind reports which decoder this deployment uses.
//
// Said outright if STELFIN_DECODER is set. Otherwise it follows the keys: a
// compatible provider's key means that provider, an Anthropic key means
// Anthropic, and no key at all means the grammar. The last used to mean
// "Anthropic, with whatever credentials its SDK can find", which on a server
// that has none is a decoder that fails on every message; a deployment that
// wants that behaviour asks for it by name.
func (c *Config) DecoderKind() string {
	switch {
	case c.Decoder != "":
		return c.Decoder
	case c.DecoderAPIKey != "":
		return DecoderOpenAI
	case c.AnthropicAPIKey != "":
		return DecoderAnthropic
	}
	return DecoderGrammar
}

// defaultTestnetHorizon is where an unconfigured deployment points. Named so
// the public-network check can recognise a deployment that forgot to change it.
const defaultTestnetHorizon = "https://horizon-testnet.stellar.org"

// secureOrLocal reports whether a URL is https, or plain http to this machine.
//
// The host is parsed rather than prefix-matched: "http://localhost.evil.example"
// starts with "http://localhost" and is not this machine.
func secureOrLocal(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	switch u.Scheme {
	case "https":
		return true
	case "http":
		host := u.Hostname()
		return host == "localhost" || host == "127.0.0.1" || host == "::1"
	}
	return false
}

// isSnowflake reports whether s is a Discord snowflake: a non-empty run of
// ASCII digits. Discord's are decimal 64-bit integers; allowing nothing else
// also keeps anything that could alter a REST path out of it.
func isSnowflake(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// hasWebhookBaseURL reports whether baseURL is a public https origin that
// configures a Telegram webhook URL. Mirrors internal/app's telegramWebhookURL.
func hasWebhookBaseURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != ""
}

// telegramMinSecretLength mirrors telegram.MinSecretLength. Duplicated rather
// than imported so this package keeps depending on nothing but the SDK: config
// is loaded before any transport is constructed, and a validation failure here
// should read as a configuration problem rather than a transport one.
const telegramMinSecretLength = 32

// HasTelegram reports whether the Telegram transport is configured.
func (c *Config) HasTelegram() bool { return c.TelegramBotToken != "" }

// HasSlack reports whether the Slack transport is configured.
func (c *Config) HasSlack() bool { return c.SlackBotToken != "" }

// HasDiscord reports whether the Discord transport is configured.
func (c *Config) HasDiscord() bool { return c.DiscordPublicKey != "" }

// HasWebAuth reports whether SEP-10 linking is configured.
func (c *Config) HasWebAuth() bool { return c.WebAuthSeed != "" }

// HasSoroban reports whether contract calls are available on this deployment.
func (c *Config) HasSoroban() bool { return c.SorobanRPCURL != "" }

// IsMainnet reports whether this configuration points at the public network.
func (c *Config) IsMainnet() bool {
	return c.NetworkPassphrase == network.PublicNetworkPassphrase
}

// Redacted returns the configuration with secrets removed, for logging at
// startup. Every field here is one a reader needs to confirm the process came
// up pointed at what they intended.
func (c *Config) Redacted() map[string]any {
	network := "testnet"
	if c.IsMainnet() {
		network = "public"
	}
	return map[string]any{
		"http_addr":         c.HTTPAddr,
		"base_url":          c.BaseURL,
		"network":           network,
		"horizon_url":       c.HorizonURL,
		"soroban_rpc":       c.HasSoroban(),
		"asset":             c.AssetCode + ":" + c.AssetIssuer,
		"telegram":          c.HasTelegram(),
		"telegram_poll":     c.TelegramPoll,
		"discord":           c.HasDiscord(),
		"discord_dev_guild": c.DiscordDevGuildID != "",
		"slack":             c.HasSlack(),
		"web_auth":          c.HasWebAuth(),
		"decoder_effort":    c.DecoderEffort,
		"decoder":           c.DecoderKind(),
		"decoder_model":     c.DecoderModel,
		"read_only":         c.ReadOnly,
		"read_only_file":    c.ReadOnlyFile,
		"connector_key":     len(c.ConnectorKey) > 0,
		"contract_calls":    c.ContractCalls,
		"google_sheets":     len(c.GoogleServiceAccount) > 0,
		"max_payment":       c.MaxPayment,
		"max_daily":         c.MaxDaily,
		"shutdown_grace":    c.ShutdownGrace.String(),
		// Secrets are named, never valued, so a startup log confirms they were
		// supplied without disclosing them.
		"secrets_present": "treasury seed, confirm secret",
	}
}
