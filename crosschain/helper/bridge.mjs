// What stelfin asks of @xebra/sdk, for a treasury that pays somebody on another
// chain: is this address one, what does it cost, and what exactly does the
// treasury ask the bridge for.
//
// It holds no key, and its answers are not trusted. stelfin reads the request
// back and checks every field that decides where money goes, the member's
// browser reads it again, and the treasury's own rule decides in the end.

import { Account, Contract, TransactionBuilder, nativeToScVal, rpc, scValToNative } from "@stellar/stellar-sdk";
import { APPROVAL_TTL_LEDGERS, WRAPPER_ERRORS, encodeBridgeRequest } from "@xebra/sdk/build";
import {
  checkEvmAddress,
  chooseMaxFee,
  formatUsdc,
  forwardBoundHolds,
  minimumForwardedAmount,
  suggestedMinimum,
  withTableCeiling,
} from "@xebra/sdk/core";

// Stellar has one kind of finality, which Circle numbers so.
const STANDARD = 2000;
// How long the bridge accepts the request for. The allowance inside it runs out
// first, in about five minutes.
const DEADLINE_SECONDS = 600n;
// As the SDK's own builder does: the server that simulates may be a few ledgers
// behind the one that said what the latest is.
const LEDGER_MARGIN = 5;
// Reads are simulated in the name of an account nobody has the key to.
const NOBODY = "GAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAWHF";

/** Something to tell the person who asked, and not a fault. */
export class Refusal extends Error {
  constructor(code, message) {
    super(message);
    this.code = code;
  }
}

/** The network, or Circle, did not answer. */
export class Unavailable extends Error {}

/** Reads from the bridge's contract over Soroban RPC. */
export function sorobanReader(net) {
  const server = new rpc.Server(net.rpc);
  return {
    async latestLedger() {
      try {
        return (await server.getLatestLedger()).sequence;
      } catch (err) {
        throw new Unavailable("Stellar did not answer", { cause: err });
      }
    },
    async read(fn, ...args) {
      const tx = new TransactionBuilder(new Account(NOBODY, "0"), {
        fee: "100",
        networkPassphrase: net.passphrase,
      })
        .addOperation(new Contract(net.bridge).call(fn, ...args))
        .setTimeout(60)
        .build();
      let sim;
      try {
        sim = await server.simulateTransaction(tx);
      } catch (err) {
        throw new Unavailable("Stellar did not answer", { cause: err });
      }
      if (rpc.Api.isSimulationError(sim)) {
        const code = /Error\(Contract, #(\d+)\)/.exec(sim.error)?.[1];
        const name = WRAPPER_ERRORS[Number(code)];
        if (!name) throw new Unavailable(`the bridge could not be read: ${sim.error.split("\n")[0]}`);
        throw new Refusal("bridge_refused", `The bridge won't take that payment (${name}).`);
      }
      return scValToNative(sim.result.retval);
    },
  };
}

export function createBridge({ net, stellar = sorobanReader(net), fetch = globalThis.fetch, now = Date.now }) {
  const chainOf = (id) => {
    const chain = net.chains.find((c) => c.id === id);
    if (!chain) {
      throw new Refusal("unknown_chain", `I can send to ${net.chains.map((c) => c.id).join(", ")}, and not to ${id}.`);
    }
    return chain;
  };

  const circle = async (path) => {
    let res;
    try {
      res = await fetch(`${net.iris}${path}`, { signal: AbortSignal.timeout(10_000) });
    } catch (err) {
      throw new Unavailable("Circle did not answer", { cause: err });
    }
    if (res.status === 404) return null;
    if (!res.ok) throw new Unavailable(`Circle answered ${res.status}`);
    return res.json();
  };

  /** An address on another chain, as Circle's messages carry it. */
  function recipient({ chain: id, address }) {
    const chain = chainOf(id);
    const checked = checkEvmAddress(String(address ?? ""), { chainName: chain.name, unsafe: chain.unsafe });
    if (!checked.ok) throw new Refusal("bad_address", checked.error);
    return { chain: chain.id, name: chain.name, domain: chain.domain, recipient: Buffer.from(checked.bytes).toString("hex") };
  }

  /** The request a treasury makes of the bridge, and what it costs. */
  async function prepare({ user, chain: id, address, amount: text }) {
    const to = recipient({ chain: id, address });
    const chain = chainOf(id);
    if (!/^[1-9][0-9]{0,18}$/.test(String(text))) throw new Refusal("bad_amount", "That is not an amount.");
    const amount = BigInt(text);

    const [paused, domains, params, quotes, ledger] = await Promise.all([
      stellar.read("is_paused"),
      stellar.read("get_domains"),
      stellar.read("get_params"),
      circle(`/v2/burn/USDC/fees/27/${chain.domain}?forward=true`),
      stellar.latestLedger(),
    ]);
    if (paused) throw new Refusal("paused", "The bridge is paused at the moment. Nothing was built.");
    const cfg = domains.find((d) => d.domain === chain.domain);
    if (!cfg) throw new Refusal("unknown_chain", `The bridge doesn't send to ${chain.name} at the moment.`);
    const quote = quotes?.find((q) => q.finalityThreshold === STANDARD)?.forwardFee;
    if (!quote) throw new Unavailable("Circle gave no price");

    const choice = chooseMaxFee({
      quote,
      needsAccount: false,
      cfg: withTableCeiling(
        {
          forward: cfg.forward,
          maxForwardFee: cfg.max_forward_fee,
          accountCreation: cfg.account_creation,
          maxForwardFeeNewAccount: cfg.max_forward_fee_new_account,
        },
        chain.ceilingUnits,
      ),
      destinationName: chain.name,
    });
    if (!choice.ok) throw new Refusal("fee_too_high", choice.reason);

    const terms = { feeBps: BigInt(params.fee_bps), minFee: params.min_fee };
    if (amount < params.min_transfer || !forwardBoundHolds(amount, choice.maxFee, terms)) {
      const least = minimumForwardedAmount(choice.maxFee, terms);
      const shown = least > params.min_transfer ? suggestedMinimum(least) : params.min_transfer;
      throw new Refusal("too_small", `The least that can be sent to ${chain.name} at the moment is ${formatUsdc(shown)} USDC.`);
    }

    const priced = await stellar.read(
      "quote",
      nativeToScVal(amount, { type: "i128" }),
      nativeToScVal(false),
      nativeToScVal(chain.domain, { type: "u32" }),
      nativeToScVal(choice.maxFee, { type: "i128" }),
    );
    const request = encodeBridgeRequest({
      user,
      amount,
      destinationDomain: chain.domain,
      mintRecipient: Buffer.from(to.recipient, "hex"),
      maxFee: choice.maxFee,
      minFinalityThreshold: STANDARD,
      recipientNeedsAccount: false,
      recipientOwner: new Uint8Array(32),
      approvalExpirationLedger: ledger + APPROVAL_TTL_LEDGERS - LEDGER_MARGIN,
      // The fee that was quoted is the most that can be taken.
      maxWrapperFee: priced.fee,
      deadline: BigInt(Math.floor(now() / 1000)) + DEADLINE_SECONDS,
    });
    return {
      ...to,
      request: request.toXDR("base64"),
      fee: priced.fee.toString(),
      arrives: (priced.net_burned - choice.maxFee).toString(),
    };
  }

  /** Where each payment that left in a Stellar transaction has got to. */
  async function delivery(tx) {
    if (!/^[0-9a-f]{64}$/.test(tx)) throw new Refusal("bad_transaction", "That is not a transaction.");
    const messages = (await circle(`/v2/messages/27?transactionHash=${tx}`))?.messages ?? [];
    // Circle lists a message before it has read it.
    return { payments: messages.filter((m) => m.decodedMessage?.decodedMessageBody).map(reported) };
  }

  function reported(message) {
    const { destinationDomain, decodedMessageBody } = message.decodedMessage;
    const domain = Number(destinationDomain);
    const chain = net.chains.find((c) => c.domain === domain);
    const forward = String(message.forwardState ?? "").toUpperCase();
    // CONFIRMED is in a block there. COMPLETE comes when that block is final.
    const state = forward === "CONFIRMED" || forward === "COMPLETE" ? "arrived" : forward === "FAILED" ? "failed" : "waiting";
    const hash = /^0x[0-9a-fA-F]{64}$/.test(message.forwardTxHash ?? "") ? message.forwardTxHash : "";
    return {
      state,
      chain: chain?.name ?? "",
      domain,
      address: String(decodedMessageBody.mintRecipient).toLowerCase(),
      link: chain && hash ? `${chain.explorer}/tx/${hash}` : "",
    };
  }

  return { recipient, prepare, delivery };
}
