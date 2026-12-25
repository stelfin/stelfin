// What a change to a smart account's rules is, read out of the call.
//
// A treasury held by a smart account (OpenZeppelin stellar-accounts v0.8.0) is
// governed by its context rules: who may sign for what, how many of them, and
// under which policies. Members agreeing a change to those rules are agreeing
// to exactly the values in the call, so this turns the call into a sentence
// from those values and from nothing else, the way treasury.js does for a
// dao_treasury.
//
// The same two things make it safe. The interface is pinned here: the seven
// functions below are the account's rule-changing functions at v0.8.0, and a
// call to anything else, or with a value more or less, or of the wrong type,
// is refused rather than read. smartaccount.test.js checks this table against
// the signatures copied from that tag, in web/testdata. And nothing here is a
// guess: where the call names a rule, a signer or a policy only by its number
// on the account, the sentence says the number, and says that what it stands
// for is on the ledger.
//
// A policy is a contract, named in the call by its address. What it does is
// not in the call, so only a policy whose address is pinned below is read and
// put into words; any other is shown as a policy this page does not know.
(function (root, factory) {
  if (typeof module === "object" && module.exports) {
    module.exports = factory(require("./treasury.js"));
  } else {
    root.StelfinSmartAccount = factory(root.StelfinTreasury);
  }
})(typeof self !== "undefined" ? self : this, function (StelfinTreasury) {
  "use strict";

  const { parse, units, Refused } = StelfinTreasury;
  const { as, address, whole, amount, struct } = StelfinTreasury.readers;

  // The account's rule-changing functions, and their arguments in order, as
  // packages/accounts/src/smart_account/mod.rs declares them at v0.8.0 (the
  // Env every one of them takes first is not an argument on the wire).
  const INTERFACE = {
    add_context_rule: [
      ["context_type", "ContextRuleType"],
      ["name", "String"],
      ["valid_until", "Option<u32>"],
      ["signers", "Vec<Signer>"],
      ["policies", "Map<Address, Val>"],
    ],
    update_context_rule_valid_until: [
      ["context_rule_id", "u32"],
      ["valid_until", "Option<u32>"],
    ],
    remove_context_rule: [["context_rule_id", "u32"]],
    add_signer: [
      ["context_rule_id", "u32"],
      ["signer", "Signer"],
    ],
    remove_signer: [
      ["context_rule_id", "u32"],
      ["signer_id", "u32"],
    ],
    add_policy: [
      ["context_rule_id", "u32"],
      ["policy", "Address"],
      ["install_param", "Val"],
    ],
    remove_policy: [
      ["context_rule_id", "u32"],
      ["policy_id", "u32"],
    ],
  };

  // The types those arguments are made of: an enum's variants with what each
  // carries, and a struct's fields. From smart_account/storage.rs and the
  // three policies' files under policies/.
  const TYPES = {
    ContextRuleType: {
      Default: [],
      CallContract: ["Address"],
      CreateContract: ["BytesN<32>"],
      CreateContractExternalRef: ["Address", "String"],
    },
    Signer: {
      Delegated: ["Address"],
      External: ["Address", "Bytes"],
    },
    SimpleThresholdAccountParams: { threshold: "u32" },
    WeightedThresholdAccountParams: { signer_weights: "Map<Signer, u32>", threshold: "u32" },
    SpendingLimitAccountParams: { spending_limit: "i128", period_ledgers: "u32" },
  };

  // The policy contracts this page reads, by address. A policy contract is
  // deployed once and serves every account that installs it, so these are
  // stelfin's own deployments, written here when they are made, the way a
  // treasury's interface is written into treasury.js. They are the `instance`s
  // in contracts/deployments.json, which smartaccount.test.js checks. The payee
  // policy is not here: this page has no words for one yet, so it reads as one
  // the page does not know, which is the safe way to be wrong.
  const POLICIES = {
    CAYOUQNX5CTYZA32SF26EMH5SBPE4YMQ4WQMQTZAKSQS6Y5OBJAXRTIM: "simple_threshold",
    CA5KDGHNBGWEKZ5YOSJEORZMPHHJRCSO3QZCENIU4OATF6LFUSFDJQ74: "spending_limit",
  };

  const POLICY_KINDS = ["simple_threshold", "weighted_threshold", "spending_limit"];

  const COUNTS = ["no values", "one value", "two values", "three values", "four values", "five values"];

  // An enum variant: a list whose first item is the variant's name and whose
  // other items are what it carries. A variant with nothing is a list of one.
  function variant(node, type, what) {
    if (!node || node.type !== "vec" || node.items.length === 0 || node.items[0].type !== "sym") {
      throw new Refused(what + " is not the shape this account takes");
    }
    const name = node.items[0].value;
    const variants = TYPES[type];
    if (!Object.prototype.hasOwnProperty.call(variants, name)) {
      throw new Refused(what + " is a kind this page does not know how to read");
    }
    const payload = node.items.slice(1);
    if (payload.length !== variants[name].length) {
      throw new Refused(what + " is not the shape this account takes");
    }
    return { name, payload };
  }

  // An Option<u32>: nothing, or a ledger.
  function maybeLedger(node, what) {
    if (node && node.type === "void") {
      if (node.value !== "") throw new Refused(what + " could not be read");
      return null;
    }
    return whole(node, "u32", what);
  }

  const until = (ledger) => (ledger === null ? "with no end" : "until ledger " + ledger);

  function bytes(node, length, what) {
    const hex = as(node, "bytes", what);
    if (!/^([0-9a-f]{2})*$/.test(hex) || (length !== undefined && hex.length !== length * 2)) {
      throw new Refused(what + " is not the bytes this account takes");
    }
    return hex;
  }

  // Text the call carries, such as a rule's name, as it reads once the
  // escaping scval.js adds is taken off. Text that would not show as what it
  // is (control characters, or the invisible ones that reorder or hide what
  // follows them) is refused rather than shown.
  function text(node, what) {
    const escaped = as(node, "str", what);
    let out = "";
    for (let i = 0; i < escaped.length; i++) {
      if (escaped[i] !== "\\") {
        out += escaped[i];
        continue;
      }
      const next = escaped[i + 1];
      if (next === "\\") out += "\\";
      else if (next === "n") out += "\n";
      else if (next === "r") out += "\r";
      else if (next === "t") out += "\t";
      else if (next === "u" && /^[0-9a-f]{4}$/.test(escaped.slice(i + 2, i + 6))) {
        out += String.fromCharCode(parseInt(escaped.slice(i + 2, i + 6), 16));
        i += 4;
      } else throw new Refused(what + " could not be read");
      i++;
    }
    if (/[\p{Cc}\p{Cf}\p{Zl}\p{Zp}]/u.test(out)) {
      throw new Refused(what + " has characters in it that would not show as they are");
    }
    return out;
  }

  function signer(node, what) {
    const v = variant(node, "Signer", what);
    if (v.name === "Delegated") {
      const who = address(v.payload[0], what);
      return { text: who, row: { label: "Signer", value: who, code: true } };
    }
    const verifier = address(v.payload[0], "the verifier of " + what);
    const key = bytes(v.payload[1], undefined, "the key of " + what);
    const said = "the key " + key + ", checked by the contract " + verifier;
    return { text: said, row: { label: "Signer", value: key, note: "a key checked by the contract " + verifier, code: true } };
  }

  function signers(node) {
    if (!node || node.type !== "vec") throw new Refused("its signers are not a list");
    return node.items.map((item, i) => signer(item, "signer " + (i + 1)));
  }

  function scope(node, expected, tokens) {
    const v = variant(node, "ContextRuleType", "what the rule is for");
    switch (v.name) {
      case "Default":
        return { text: "for anything this treasury's account does, changing its rules included", token: null };
      case "CallContract": {
        const contract = address(v.payload[0], "the contract the rule is for");
        if (contract === expected.account) {
          return {
            text: "for calls to this treasury's own account, which include changing its rules",
            token: null,
          };
        }
        const name = tokens[contract];
        return {
          text: "for calls to the contract " + contract + (name ? " (" + name + ")" : ""),
          token: contract,
        };
      }
      case "CreateContract":
        return {
          text: "for deploying contracts from the code with hash " + bytes(v.payload[0], 32, "the code hash"),
          token: null,
        };
      case "CreateContractExternalRef":
        return {
          text:
            "for deploying contracts from the code " +
            address(v.payload[0], "the code's owner") +
            " keeps under the tag \"" +
            text(v.payload[1], "the code's tag") +
            "\"",
          token: null,
        };
    }
    throw new Refused("what the rule is for is a kind this page does not know how to read");
  }

  // What a policy's setting says, in words. kind is the pinned kind of the
  // policy's address, or undefined for one this page does not know.
  //
  // `of` is how the sentence names the signers: "these 3 signers" when the
  // call lists them, "its signers" when the rule is already on the ledger.
  // `token` is the contract a spending limit counts in, when the call says.
  function policy(kind, contract, node, of, token, tokens) {
    if (!kind) {
      return {
        text: "a policy this page does not know (" + contract + "), whose conditions it cannot read",
        row: { label: "Policy", value: contract, note: "not one this page knows: its setting is not read", code: true },
      };
    }
    if (kind === "simple_threshold") {
      const f = struct(node, Object.keys(TYPES.SimpleThresholdAccountParams), "the threshold's setting");
      const n = whole(f.threshold, "u32", "the threshold");
      const said = "needing " + n + " of " + of;
      return { text: said, row: { label: "Needs", value: n + " of " + of, note: "simple threshold, " + contract } };
    }
    if (kind === "weighted_threshold") {
      const f = struct(node, Object.keys(TYPES.WeightedThresholdAccountParams), "the weighted threshold's setting");
      const threshold = whole(f.threshold, "u32", "the weighted threshold");
      if (!f.signer_weights || f.signer_weights.type !== "map") {
        throw new Refused("the weights of the weighted threshold are not the shape it takes");
      }
      const weights = f.signer_weights.entries.map(
        ([key, val], i) =>
          signer(key, "weighted signer " + (i + 1)).text + " (weight " + whole(val, "u32", "a weight") + ")"
      );
      const said =
        "needing a total weight of " + threshold + " from these weights: " + (weights.join(", ") || "none");
      return {
        text: said,
        row: { label: "Needs", value: "a total weight of " + threshold, note: "weighted threshold, " + contract },
        weights,
      };
    }
    const f = struct(node, Object.keys(TYPES.SpendingLimitAccountParams), "the spending limit's setting");
    const limit = amount(f.spending_limit, "the spending limit");
    const period = whole(f.period_ledgers, "u32", "the spending limit's period");
    const name = token && tokens[token];
    const sum = name
      ? units(limit) + " " + name
      : limit + " of the smallest unit of " + (token ? "that token" : "whatever the rule pays");
    const said = "paying out at most " + sum + " in any " + period + " ledgers";
    return { text: said, row: { label: "Limit", value: "at most " + sum + " in any " + period + " ledgers", note: "spending limit, " + contract } };
  }

  function kindOf(contract, policies) {
    const kind = Object.prototype.hasOwnProperty.call(policies, contract) ? policies[contract] : undefined;
    return POLICY_KINDS.includes(kind) ? kind : undefined;
  }

  function ruleNumber(node) {
    return whole(node, "u32", "the rule");
  }

  const CALLS = {
    add_context_rule(args, expected, policies, tokens) {
      const rule = scope(args[0], expected, tokens);
      const name = text(args[1], "the rule's name");
      const end = maybeLedger(args[2], "when the rule ends");
      const who = signers(args[3]);
      if (!args[4] || args[4].type !== "map") throw new Refused("its policies are not the shape this account takes");

      const of = who.length === 1 ? "this signer" : "these " + who.length + " signers";
      const clauses = [];
      const policyRows = [];
      for (const [key, val] of args[4].entries) {
        const contract = address(key, "a policy");
        const p = policy(kindOf(contract, policies), contract, val, of, rule.token, tokens);
        clauses.push(p.text);
        policyRows.push(p.row);
      }
      // A rule with no policies needs every one of its signers
      // (packages/accounts/src/smart_account/storage.rs, authenticate).
      if (clauses.length === 0) {
        clauses.push(who.length === 1 ? "needing this signer" : "needing all " + who.length + " of these signers");
      }
      const named = name === "" ? "an unnamed rule" : "a rule named \"" + name + "\"";
      const sentence =
        "Add " + named + " " + rule.text + ", " + clauses.join(", and ") +
        (who.length ? ": " + who.map((s) => s.text).join(", ") : "") + ", " + until(end) + ".";
      return {
        heading: "Add a rule",
        sentence,
        what: "From then on the account will accept what this rule covers whenever it is met. Where more than one rule covers a call, the one met is the one that counts.",
        rows: [
          { label: "Rule", value: name === "" ? "(no name)" : name },
          { label: "For", value: rule.text },
          ...who.map((s) => s.row),
          ...policyRows,
          { label: "Lasts", value: until(end) },
        ],
      };
    },
    update_context_rule_valid_until(args) {
      const id = ruleNumber(args[0]);
      const end = maybeLedger(args[1], "when the rule ends");
      return {
        heading: "Change when rule " + id + " ends",
        sentence: "Make rule " + id + " last " + until(end) + ".",
        what: "The call names the rule by its number on the account; which rule that is, and what it allows, is on the ledger. A rule that has ended can no longer be used, and if it is the last that can change the rules, nothing could change them again.",
        rows: [
          { label: "Rule", value: id.toString() },
          { label: "Lasts", value: until(end) },
        ],
      };
    },
    remove_context_rule(args) {
      const id = ruleNumber(args[0]);
      return {
        heading: "Remove rule " + id,
        sentence: "Remove rule " + id + ".",
        what: "The call names the rule by its number on the account; which rule that is, and what it allowed, is on the ledger. If it is the last rule that can change the rules, nothing could change them again.",
        rows: [{ label: "Rule", value: id.toString() }],
      };
    },
    add_signer(args) {
      const id = ruleNumber(args[0]);
      const s = signer(args[1], "the signer");
      return {
        heading: "Add a signer to rule " + id,
        sentence: "Add " + s.text + " to rule " + id + " as a signer.",
        what: "The rule's threshold does not change with it, so the same number of signatures becomes a smaller share of the rule's signers.",
        rows: [{ label: "Rule", value: id.toString() }, s.row],
      };
    },
    remove_signer(args) {
      const id = ruleNumber(args[0]);
      const n = whole(args[1], "u32", "the signer");
      return {
        heading: "Remove signer " + n + " from rule " + id,
        sentence: "Remove signer " + n + " from rule " + id + ".",
        what: "The call names the signer by its number on the account, not by address; who that is is on the ledger. The rule's threshold does not change with it, and a threshold above the signers left would make the rule unusable.",
        rows: [
          { label: "Rule", value: id.toString() },
          { label: "Signer", value: "number " + n },
        ],
      };
    },
    add_policy(args, expected, policies, tokens) {
      const id = ruleNumber(args[0]);
      const contract = address(args[1], "the policy");
      const p = policy(kindOf(contract, policies), contract, args[2], "its signers", null, tokens);
      return {
        heading: "Add a policy to rule " + id,
        sentence: "Add a policy to rule " + id + ": " + p.text + ".",
        what: "From then on rule " + id + " is met only when this policy agrees as well. Which rule that is is on the ledger.",
        rows: [{ label: "Rule", value: id.toString() }, p.row],
      };
    },
    remove_policy(args) {
      const id = ruleNumber(args[0]);
      const n = whole(args[1], "u32", "the policy");
      return {
        heading: "Remove policy " + n + " from rule " + id,
        sentence: "Remove policy " + n + " from rule " + id + ".",
        what: "The call names the policy by its number on the account; which policy that is is on the ledger. Whatever it required stops being required, and a rule left with no policies needs every one of its signers.",
        rows: [
          { label: "Rule", value: id.toString() },
          { label: "Policy", value: "number " + n },
        ],
      };
    },
  };

  function field(op, label) {
    const f = op.fields.find((x) => x.label === label);
    if (!f) throw new Refused("it is missing its " + label);
    return f.value;
  }

  // read turns a described envelope into the change it makes, or refuses.
  //
  // expected names the treasury's account and the wallet the link was issued
  // to, and may carry the token names treasury.tokens worked out; nothing else
  // in it is read. `policies` is for the tests: the page leaves it out and
  // reads the pinned table above.
  function read(d, expected, policies) {
    policies = policies || POLICIES;
    if (d.operations.length !== 1) {
      throw new Refused("it does " + d.operations.length + " things, and a change to the rules is one");
    }
    const op = d.operations[0];
    if (op.type !== "invoke_contract") throw new Refused("it is not a call to a contract");
    if (op.source && op.source !== d.source) throw new Refused("its operation comes from a different account");
    if (d.source !== expected.member) throw new Refused("it is not sent from the wallet this link was made for");
    if (d.memo_type !== "none") throw new Refused("it carries a memo, and a change to the rules has none");

    // The account authorises a change to its own rules, and you may
    // authorise sending it. An entry in anybody else's name is somebody
    // else's authority, and what it authorises is not in this description.
    const authorizations = Number(field(op, "authorizations"));
    for (let i = 0; i < authorizations; i++) {
      const by = field(op, "authorized by " + i);
      if (by !== "the transaction's source account" && by !== d.source && by !== expected.account) {
        throw new Refused("it asks somebody other than you or the treasury's account to authorise something");
      }
    }

    const contract = field(op, "contract");
    if (contract !== expected.account) throw new Refused("it calls a contract that is not this treasury's account");
    const name = field(op, "function");
    if (!Object.prototype.hasOwnProperty.call(CALLS, name)) {
      throw new Refused("it calls " + name + ", which is not a change to the rules this page reads");
    }
    const count = Number(field(op, "arguments"));
    const takes = INTERFACE[name].length;
    if (count !== takes) {
      throw new Refused(name + " takes " + COUNTS[takes] + " and this has " + count);
    }
    const args = [];
    for (let i = 0; i < count; i++) args.push(parse(field(op, "arg " + i)));

    const out = CALLS[name](args, expected, policies, expected.tokens || {});
    out.kind = name;
    out.function = name;
    out.account = expected.account;
    return out;
  }

  return { read, INTERFACE, TYPES, POLICIES, Refused };
});
