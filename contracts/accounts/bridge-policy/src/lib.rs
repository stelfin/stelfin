#![no_std]

//! Payments in one token, on Stellar and off it, as a policy for an
//! OpenZeppelin `stellar-accounts` 0.8.0 smart account.
//!
//! Enough members of a rule it is attached to can pay the Stellar addresses on
//! its list, and send the token through one bridge to the addresses on other
//! chains on its list. Both count against one limit over a rolling window. The
//! rule can authorise nothing else.
//!
//! The bridge is Xebra's `XebraCctpWrapper` v2, which takes its fee and has
//! Circle burn the rest and mint it on the other chain. It is on testnet and
//! has not been audited, and neither has this.
//!
//! # What a payment to another chain is
//!
//! The account authorises four calls for it, and each is checked here on its
//! own, against the rule's lists and limit and not against the other three:
//!
//! | Call | Passes when | Counts |
//! |---|---|---|
//! | `bridge.bridge(request)` | it is for this account, to a listed address | no |
//! | `token.transfer(account, bridge, fee)` | within the limit | yes |
//! | `token.approve(account, messenger, …)` | the spender is Circle's messenger | no |
//! | `messenger.deposit_for_burn_with_hook(…)` | to a listed address, within the limit | yes |
//!
//! The burn is the call that sends money away, so it is the one that is checked
//! in full. The messenger burns only what the account authorises it to, so an
//! allowance to it moves nothing by itself.
//!
//! Several can be made at once, on one signature, through Xebra's
//! `XebraBatchRouter`: `batcher.batch(account, requests)`. The router calls the
//! bridge once for each and holds nothing. The account authorises the batch and
//! then every call in the table for every payment in it, so each payment is
//! checked and counted as if it had been made alone, and one that is refused
//! undoes them all.
//!
//! # What it does not do
//!
//! - **It does not know what a fee should be.** Members the rule trusts could
//!   pay the bridge's contract up to the limit and send nothing. The bridge
//!   would keep it. The limit holds, and the money does not come back.
//! - **It does not know that a listed address is right for its chain.** Circle
//!   mints to it whatever it is. There is no refund.
//! - **It does not bind other rules**, for the reason `payee-policy` gives.
//!
//! # Why it counts signers
//!
//! The four calls are to three contracts, so the rule is a `Default` one, which
//! matches every call there is, and this policy is all that narrows it. A rule
//! that lost its policy and kept a threshold policy beside it would let one
//! member do anything. A rule with no policies needs all of its signers. So
//! this one counts them itself, and has to be the rule's only policy.
//!
//! # Whose lists
//!
//! Lists are kept per smart account and per rule, so one deployment serves every
//! treasury. They do not change: a treasury that wants other ones removes the
//! rule and adds another, which takes its threshold. The bridge and the
//! messenger are fixed when this is deployed, and so is the batcher. There is no administrator and no
//! upgrade.

use soroban_sdk::{
    auth::{Context, ContractContext},
    contract, contracterror, contractevent, contractimpl, contracttype, panic_with_error,
    symbol_short, Address, Bytes, BytesN, Env, IntoVal, MuxedAddress, Symbol, TryFromVal, Val, Vec,
};
use stellar_accounts::{
    policies::{
        spending_limit::{self, SpendingLimitAccountParams, SpendingLimitData},
        Policy,
    },
    smart_account::{ContextRule, ContextRuleType, Signer},
};

#[cfg(test)]
mod test;

/// The most addresses each of a rule's two lists holds.
pub const MAX_LISTED: u32 = 50;

/// As `payee-policy` keeps its lists, and as OpenZeppelin's policies do.
const DAY_IN_LEDGERS: u32 = 17_280;
const KEEP_LEDGERS: u32 = 30 * DAY_IN_LEDGERS;
const RENEW_BELOW: u32 = KEEP_LEDGERS - DAY_IN_LEDGERS;

/// Asks Circle to deliver on the other chain: `cctp-forward`, padded, with a
/// version and a length of zero.
/// <https://developers.circle.com/cctp/concepts/forwarding-service>
const FORWARD_HOOK: [u8; 32] = *b"cctp-forward\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0";

/// Circle's fee for delivering is at most a tenth of what is burned, as the
/// bridge holds it to. Circle keeps all of what is offered.
const MAX_DELIVERY_SHARE: i128 = 10;

/// Why the policy refused. A limit that is passed is OpenZeppelin's 3221.
#[contracterror]
#[derive(Clone, Copy, Debug, Eq, PartialEq, PartialOrd, Ord)]
#[repr(u32)]
pub enum BridgePolicyError {
    /// The rule has no lists here.
    NotInstalled = 4101,
    /// The rule already has lists here.
    AlreadyInstalled = 4102,
    /// Only a `Default` rule can carry it, with no other policy.
    OnlyItsOwnRule = 4103,
    /// The call is not one of the kinds this allows.
    NotAllowed = 4104,
    /// The payment is to somebody who is not listed.
    NotListed = 4105,
    /// Fewer members signed than the rule needs.
    TooFewSigners = 4106,
    /// A list is too long, names somebody twice, or names nobody that could be
    /// paid; or the threshold is not one the rule's signers can meet.
    InvalidParams = 4107,
}

/// An address on another chain.
#[contracttype]
#[derive(Clone, Debug, Eq, PartialEq)]
pub struct Recipient {
    /// As Circle's messages carry it: 32 bytes, an EVM address in the last 20.
    pub address: BytesN<32>,
    /// Circle's number for the chain. Base is 6.
    pub domain: u32,
}

/// What a rule is installed with.
#[contracttype]
#[derive(Clone, Debug, Eq, PartialEq)]
pub struct BridgePolicyAccountParams {
    pub limit: i128,
    /// Whom the rule may pay on Stellar. Empty means nobody.
    pub payees: Vec<Address>,
    pub period_ledgers: u32,
    /// Whom it may pay on other chains. Empty means nobody.
    pub recipients: Vec<Recipient>,
    pub threshold: u32,
    pub token: Address,
}

/// What a rule allows, apart from its limit.
#[contracttype]
#[derive(Clone, Debug, Eq, PartialEq)]
pub struct Reach {
    pub payees: Vec<Address>,
    pub recipients: Vec<Recipient>,
    pub threshold: u32,
    pub token: Address,
}

/// What `XebraCctpWrapper.bridge` takes.
#[contracttype]
#[derive(Clone, Debug, Eq, PartialEq)]
pub struct BridgeRequest {
    pub user: Address,
    pub amount: i128,
    pub destination_domain: u32,
    pub mint_recipient: BytesN<32>,
    pub max_fee: i128,
    pub min_finality_threshold: u32,
    pub approval_expiration_ledger: u32,
    pub recipient_needs_account: bool,
    pub recipient_owner: BytesN<32>,
    pub max_wrapper_fee: i128,
    pub deadline: u64,
}

/// The contracts payments to other chains go through.
#[contracttype]
#[derive(Clone, Debug, Eq, PartialEq)]
pub struct Route {
    /// Calls the bridge once for each payment of several.
    pub batcher: Address,
    pub bridge: Address,
    pub messenger: Address,
}

#[contracttype]
enum Key {
    Route,
    Reach(Address, u32),
}

#[contractevent]
#[derive(Clone, Debug, Eq, PartialEq)]
pub struct BridgePolicyInstalled {
    #[topic]
    pub smart_account: Address,
    pub context_rule_id: u32,
}

#[contractevent]
#[derive(Clone, Debug, Eq, PartialEq)]
pub struct BridgePolicyUninstalled {
    #[topic]
    pub smart_account: Address,
    pub context_rule_id: u32,
}

#[contract]
pub struct BridgePolicy;

#[contractimpl]
impl Policy for BridgePolicy {
    type AccountParams = BridgePolicyAccountParams;

    fn enforce(
        e: &Env,
        context: Context,
        authenticated_signers: Vec<Signer>,
        context_rule: ContextRule,
        smart_account: Address,
    ) {
        // The account's authorisation is asked for once on every path: here for
        // what is not counted, and by `spending_limit` for what is. Asking
        // twice in one call is an error.
        let reach = load(e, context_rule.id, &smart_account);
        if authenticated_signers.len() < reach.threshold {
            panic_with_error!(e, BridgePolicyError::TooFewSigners)
        }
        let Context::Contract(ContractContext {
            contract,
            fn_name,
            args,
        }) = &context
        else {
            panic_with_error!(e, BridgePolicyError::NotAllowed)
        };
        let route = route(e);
        let called = |at: &Address, name: Symbol, takes: u32| {
            contract == at && fn_name == &name && args.len() == takes
        };
        let refuse_unless = |ok: bool, why: BridgePolicyError| {
            if !ok {
                panic_with_error!(e, why)
            }
        };
        let listed = |domain: u32, address: BytesN<32>| {
            reach.recipients.contains(Recipient { address, domain })
        };

        if called(&reach.token, symbol_short!("transfer"), 3) {
            let from: Address = argument(e, args, 0);
            let to: MuxedAddress = argument(e, args, 1);
            let amount: i128 = argument(e, args, 2);
            refuse_unless(from == smart_account, BridgePolicyError::NotAllowed);
            let to = to.address();
            refuse_unless(
                to == route.bridge || reach.payees.contains(&to),
                BridgePolicyError::NotListed,
            );
            spend(
                e,
                amount,
                &authenticated_signers,
                &context_rule,
                &reach.token,
                &smart_account,
            );
        } else if called(&reach.token, symbol_short!("approve"), 4) {
            smart_account.require_auth();
            let from: Address = argument(e, args, 0);
            let spender: Address = argument(e, args, 1);
            refuse_unless(
                from == smart_account && spender == route.messenger,
                BridgePolicyError::NotAllowed,
            );
        } else if called(&route.bridge, symbol_short!("bridge"), 1) {
            smart_account.require_auth();
            let request: BridgeRequest = argument(e, args, 0);
            refuse_unless(
                request.user == smart_account && !request.recipient_needs_account,
                BridgePolicyError::NotAllowed,
            );
            refuse_unless(
                listed(request.destination_domain, request.mint_recipient),
                BridgePolicyError::NotListed,
            );
        } else if called(&route.batcher, symbol_short!("batch"), 2) {
            // Moves nothing. The bridge is called under this for each payment,
            // and each of those calls comes here on its own.
            smart_account.require_auth();
            let user: Address = argument(e, args, 0);
            refuse_unless(user == smart_account, BridgePolicyError::NotAllowed);
        } else if called(
            &route.messenger,
            Symbol::new(e, "deposit_for_burn_with_hook"),
            9,
        ) {
            let caller: Address = argument(e, args, 0);
            let amount: i128 = argument(e, args, 1);
            let domain: u32 = argument(e, args, 2);
            let recipient: BytesN<32> = argument(e, args, 3);
            let token: Address = argument(e, args, 4);
            // Whoever is named here is the only one who can finish the
            // transfer, so it has to be nobody.
            let finisher: BytesN<32> = argument(e, args, 5);
            let delivery_fee: i128 = argument(e, args, 6);
            let hook: Bytes = argument(e, args, 8);
            refuse_unless(
                caller == smart_account
                    && token == reach.token
                    && finisher == BytesN::from_array(e, &[0; 32])
                    && hook == Bytes::from_array(e, &FORWARD_HOOK)
                    && delivery_fee >= 0
                    && delivery_fee <= amount / MAX_DELIVERY_SHARE,
                BridgePolicyError::NotAllowed,
            );
            refuse_unless(listed(domain, recipient), BridgePolicyError::NotListed);
            spend(
                e,
                amount,
                &authenticated_signers,
                &context_rule,
                &reach.token,
                &smart_account,
            );
        } else {
            panic_with_error!(e, BridgePolicyError::NotAllowed)
        }
    }

    fn install(
        e: &Env,
        install_params: Self::AccountParams,
        context_rule: ContextRule,
        smart_account: Address,
    ) {
        // `spending_limit::install`, below, asks for the account's
        // authorisation.
        if context_rule.context_type != ContextRuleType::Default || context_rule.policies.len() > 1
        {
            panic_with_error!(e, BridgePolicyError::OnlyItsOwnRule)
        }
        let key = Key::Reach(smart_account.clone(), context_rule.id);
        if e.storage().persistent().has(&key) {
            panic_with_error!(e, BridgePolicyError::AlreadyInstalled)
        }
        let p = install_params;
        if p.threshold == 0
            || p.threshold > context_rule.signers.len()
            || p.payees.len() > MAX_LISTED
            || p.recipients.len() > MAX_LISTED
        {
            panic_with_error!(e, BridgePolicyError::InvalidParams)
        }

        // Copied one at a time for the reason `payee-policy` gives: what is in
        // a Vec is not checked until it is read.
        let mut payees = Vec::new(e);
        for payee in p.payees.try_iter() {
            match payee {
                Ok(payee) if !payees.contains(&payee) => payees.push_back(payee),
                _ => panic_with_error!(e, BridgePolicyError::InvalidParams),
            }
        }
        let nobody = BytesN::from_array(e, &[0; 32]);
        let mut recipients = Vec::new(e);
        for recipient in p.recipients.try_iter() {
            match recipient {
                Ok(r) if r.address != nobody && !recipients.contains(&r) => recipients.push_back(r),
                _ => panic_with_error!(e, BridgePolicyError::InvalidParams),
            }
        }

        spending_limit::install(
            e,
            &SpendingLimitAccountParams {
                spending_limit: p.limit,
                period_ledgers: p.period_ledgers,
            },
            &about(&context_rule, &p.token),
            &smart_account,
        );
        e.storage().persistent().set(
            &key,
            &Reach {
                payees,
                recipients,
                threshold: p.threshold,
                token: p.token,
            },
        );
        BridgePolicyInstalled {
            smart_account,
            context_rule_id: context_rule.id,
        }
        .publish(e);
    }

    fn uninstall(e: &Env, context_rule: ContextRule, smart_account: Address) {
        // `spending_limit::uninstall` asks for the account's authorisation.
        let reach = load(e, context_rule.id, &smart_account);
        spending_limit::uninstall(e, &about(&context_rule, &reach.token), &smart_account);
        e.storage()
            .persistent()
            .remove(&Key::Reach(smart_account.clone(), context_rule.id));
        BridgePolicyUninstalled {
            smart_account,
            context_rule_id: context_rule.id,
        }
        .publish(e);
    }
}

#[contractimpl]
impl BridgePolicy {
    /// Fixes the bridge, the Circle contract it burns through, and the
    /// contract that makes several payments at once.
    pub fn __constructor(e: &Env, batcher: Address, bridge: Address, messenger: Address) {
        let route = Route {
            batcher,
            bridge,
            messenger,
        };
        e.storage().instance().set(&Key::Route, &route);
    }

    /// The contracts payments to other chains go through.
    pub fn get_route(e: &Env) -> Route {
        route(e)
    }

    /// What a smart account's rule may do, apart from its limit.
    pub fn get_reach(e: &Env, context_rule_id: u32, smart_account: Address) -> Reach {
        load(e, context_rule_id, &smart_account)
    }

    /// A rule's limit, its window, and what it has paid out inside it.
    pub fn get_spending_limit_data(
        e: &Env,
        context_rule_id: u32,
        smart_account: Address,
    ) -> SpendingLimitData {
        spending_limit::get_spending_limit_data(e, context_rule_id, &smart_account)
    }
}

/// Counts `amount` against the rule's limit, and refuses if it is too much.
///
/// The counting is OpenZeppelin's. It counts transfers under a rule for one
/// token, so a burn is put to it as a transfer of the same amount.
fn spend(
    e: &Env,
    amount: i128,
    signers: &Vec<Signer>,
    rule: &ContextRule,
    token: &Address,
    smart_account: &Address,
) {
    let args: Vec<Val> = (smart_account.clone(), token.clone(), amount).into_val(e);
    spending_limit::enforce(
        e,
        &Context::Contract(ContractContext {
            contract: token.clone(),
            fn_name: symbol_short!("transfer"),
            args,
        }),
        signers,
        &about(rule, token),
        smart_account,
    );
}

/// The rule as one for the token, which is the only kind `spending_limit` takes.
fn about(rule: &ContextRule, token: &Address) -> ContextRule {
    ContextRule {
        context_type: ContextRuleType::CallContract(token.clone()),
        ..rule.clone()
    }
}

/// Does not extend this contract's own lifetime. That would extend its code's
/// too, and whoever paid first after a quiet month would be charged the rent
/// for everybody. stelfin's keeper tops both up, and anyone else may.
fn route(e: &Env) -> Route {
    e.storage().instance().get(&Key::Route).unwrap()
}

/// Reads a rule's lists, and keeps them alive for having been used.
fn load(e: &Env, context_rule_id: u32, smart_account: &Address) -> Reach {
    let key = Key::Reach(smart_account.clone(), context_rule_id);
    let Some(reach) = e.storage().persistent().get(&key) else {
        panic_with_error!(e, BridgePolicyError::NotInstalled)
    };
    e.storage()
        .persistent()
        .extend_ttl(&key, RENEW_BELOW, KEEP_LEDGERS);
    reach
}

/// Reads one argument of the call being authorised, refusing the call when it
/// is not what the function takes.
fn argument<T: TryFromVal<Env, Val>>(e: &Env, args: &Vec<Val>, at: u32) -> T {
    match args.get(at).map(|value| T::try_from_val(e, &value)) {
        Some(Ok(value)) => value,
        _ => panic_with_error!(e, BridgePolicyError::NotAllowed),
    }
}
