#![no_std]

//! A payee list, as a policy for an OpenZeppelin `stellar-accounts` 0.8.0
//! smart account: a context rule it is attached to can transfer the rule's
//! token to the payees on its list, and can do nothing else.
//!
//! It is the on-chain half of the payee list in stelfin's approval policy
//! (`Payees`, with `Outside` set to refuse, in `ledger/store/policy.go`). It is
//! on testnet and has not been audited.
//!
//! # What it allows
//!
//! `transfer(from, to, amount)` on the token of a `CallContract(token)` rule,
//! where `from` is the smart account and `to` is on the list. Every other call
//! is refused, `approve` and `burn` included: an allowance given to a stranger
//! is a payment to them that happens later. Like `spending_limit`, it can only
//! be installed on a `CallContract` rule.
//!
//! An empty list means nobody, as it does in `dao_treasury`.
//!
//! A payee is an account or a contract, never a muxed address. A transfer to a
//! muxed `M…` address is a transfer to the account under it, so it is allowed
//! when that account is listed. Listing an exchange's account therefore allows
//! every deposit address the exchange has given out.
//!
//! # What it does not do
//!
//! - **It does not count signers.** A rule with no policies needs all of its
//!   signers, and a rule with any policy needs only what its policies ask for.
//!   This one asks for one signer, so on its own it would let any single member
//!   pay anybody listed. Attach a threshold policy to the same rule.
//! - **It does not bind other rules.** Whoever authorises a call names the rule
//!   it is checked against. A `Default` rule, or a second rule for the same
//!   token, pays anybody its own policies allow.
//! - **It does not outlive its removal.** Removing the policy from a rule leaves
//!   the rule's other policies in force, without the list. To stop paying,
//!   remove the rule.
//!
//! # Whose list
//!
//! A list is kept per smart account and per rule, so one deployment serves
//! every treasury. Changing one needs the authorisation of the smart account it
//! belongs to, which means passing one of that account's rules for calls to
//! this contract: its `Default` rule, unless it has made another. There is no
//! administrator and no upgrade.
//!
//! # Cost
//!
//! A list holds at most [`MAX_PAYEES`], which is 200: the most a stelfin
//! approval policy can list, so any list it accepts fits here.
//!
//! Measured on the built WASM (`stellar-cli` 28.1.0, Rust 1.99.0) with the
//! `report` test, calling the policy directly. `enforce` is for the last payee
//! on the list, the longest search there is:
//!
//! | Payees | `enforce`, instructions | List read, bytes | `install`, instructions |
//! |-------:|------------------------:|-----------------:|------------------------:|
//! |      1 |                 465,643 |              184 |                 452,630 |
//! |     20 |                 480,520 |              944 |                 593,515 |
//! |    100 |                 543,160 |            4,144 |               2,346,995 |
//! |    200 |                 621,460 |            8,144 |               7,175,845 |
//!
//! So a full list costs a payment about 156,000 instructions more than a list
//! of one, and all of `enforce` is under 0.2% of the 400,000,000 instructions
//! mainnet allowed a transaction on 2026-12-23. Most of it is the price of
//! calling a contract at all. `enforce` uses 1.2 MB of memory at any size, and
//! publishes nothing. Installing costs more because each payee is compared with
//! the ones before it, to refuse a list that names somebody twice.
//!
//! The list is one ledger entry, read whole on every payment. An entry per
//! payee would make a payment's cost constant, but installing or removing a
//! list would then touch as many entries as it has payees, in one transaction.

use soroban_sdk::{
    auth::{Context, ContractContext},
    contract, contracterror, contractevent, contractimpl, contracttype, panic_with_error,
    symbol_short, Address, Env, MuxedAddress, TryFromVal, Val, Vec,
};
use stellar_accounts::{
    policies::Policy,
    smart_account::{ContextRule, ContextRuleType, Signer},
};

#[cfg(test)]
mod test;

/// The most payees one list holds. See the module's documentation for what a
/// full list costs, and `maxPolicyPayees` in `api/policy.go` for the limit it
/// matches.
pub const MAX_PAYEES: u32 = 200;

/// How long a list is kept alive each time it is read, in ledgers: thirty days
/// at five seconds a ledger, renewed once a day at most. As OpenZeppelin's own
/// policies do. A list that lapses is archived and not lost, and until it is
/// restored nothing can be paid through its rule.
const DAY_IN_LEDGERS: u32 = 17_280;
const KEEP_LEDGERS: u32 = 30 * DAY_IN_LEDGERS;
const RENEW_BELOW: u32 = KEEP_LEDGERS - DAY_IN_LEDGERS;

/// Why the policy refused. Numbered clear of OpenZeppelin's codes, which run
/// from 3000, so that a code in a failed transaction says whose it is.
#[contracterror]
#[derive(Clone, Copy, Debug, Eq, PartialEq, PartialOrd, Ord)]
#[repr(u32)]
pub enum PayeePolicyError {
    /// The rule has no list here.
    NotInstalled = 4001,
    /// The rule already has a list here.
    AlreadyInstalled = 4002,
    /// Only a `CallContract` rule can have a payee list.
    OnlyCallContractAllowed = 4003,
    /// The call is not a transfer of the rule's token out of the smart account,
    /// or nobody signed for it.
    NotAllowed = 4004,
    /// The transfer is to somebody who is not on the list.
    PayeeNotListed = 4005,
    /// The payee is on the list already.
    AlreadyListed = 4006,
    /// The list would hold more than [`MAX_PAYEES`].
    TooManyPayees = 4007,
    /// Something on the list is not an account or a contract.
    InvalidPayee = 4008,
}

/// What a rule's list is installed with.
#[contracttype]
#[derive(Clone, Debug, Eq, PartialEq)]
pub struct PayeePolicyAccountParams {
    /// Whom the rule may pay. Empty means nobody.
    pub payees: Vec<Address>,
}

#[contracttype]
enum Key {
    /// A smart account's list for one of its rules.
    Payees(Address, u32),
}

/// A rule was given a list. The list itself is not in the event: two full ones
/// would be more than the 16,384 bytes of events mainnet allows a transaction,
/// and a treasury gives a list to every tier's rule at once. `get_payees` has it.
#[contractevent]
#[derive(Clone, Debug, Eq, PartialEq)]
pub struct PayeePolicyInstalled {
    #[topic]
    pub smart_account: Address,
    pub context_rule_id: u32,
}

/// A rule's list was removed with the policy.
#[contractevent]
#[derive(Clone, Debug, Eq, PartialEq)]
pub struct PayeePolicyUninstalled {
    #[topic]
    pub smart_account: Address,
    pub context_rule_id: u32,
}

/// A payee was added to a rule's list.
#[contractevent]
#[derive(Clone, Debug, Eq, PartialEq)]
pub struct PayeeAdded {
    #[topic]
    pub smart_account: Address,
    pub context_rule_id: u32,
    pub payee: Address,
}

/// A payee was taken off a rule's list.
#[contractevent]
#[derive(Clone, Debug, Eq, PartialEq)]
pub struct PayeeRemoved {
    #[topic]
    pub smart_account: Address,
    pub context_rule_id: u32,
    pub payee: Address,
}

#[contract]
pub struct PayeePolicy;

#[contractimpl]
impl Policy for PayeePolicy {
    type AccountParams = PayeePolicyAccountParams;

    /// Passes only a transfer of the rule's token, from the smart account, to a
    /// listed payee. Publishes nothing: the token's own `transfer` event
    /// already says who was paid.
    fn enforce(
        e: &Env,
        context: Context,
        authenticated_signers: Vec<Signer>,
        context_rule: ContextRule,
        smart_account: Address,
    ) {
        smart_account.require_auth();

        // A policy that passed with nobody signing would, as the only policy on
        // its rule, let anyone at all pay the people on the list.
        if authenticated_signers.is_empty() {
            panic_with_error!(e, PayeePolicyError::NotAllowed)
        }

        // The account has matched the call to the rule's contract already. It is
        // checked again because everything else here is only true of the token.
        let ContextRuleType::CallContract(token) = &context_rule.context_type else {
            panic_with_error!(e, PayeePolicyError::NotAllowed)
        };
        let Context::Contract(ContractContext {
            contract,
            fn_name,
            args,
        }) = &context
        else {
            panic_with_error!(e, PayeePolicyError::NotAllowed)
        };
        if contract != token || fn_name != &symbol_short!("transfer") || args.len() != 3 {
            panic_with_error!(e, PayeePolicyError::NotAllowed)
        }

        let from: Address = argument(e, args, 0);
        let to: MuxedAddress = argument(e, args, 1);
        let amount: i128 = argument(e, args, 2);
        if from != smart_account || amount < 0 {
            panic_with_error!(e, PayeePolicyError::NotAllowed)
        }
        if !load(e, context_rule.id, &smart_account).contains(to.address()) {
            panic_with_error!(e, PayeePolicyError::PayeeNotListed)
        }
    }

    fn install(
        e: &Env,
        install_params: Self::AccountParams,
        context_rule: ContextRule,
        smart_account: Address,
    ) {
        smart_account.require_auth();

        if !matches!(context_rule.context_type, ContextRuleType::CallContract(_)) {
            panic_with_error!(e, PayeePolicyError::OnlyCallContractAllowed)
        }
        let key = Key::Payees(smart_account.clone(), context_rule.id);
        if e.storage().persistent().has(&key) {
            panic_with_error!(e, PayeePolicyError::AlreadyInstalled)
        }
        if install_params.payees.len() > MAX_PAYEES {
            panic_with_error!(e, PayeePolicyError::TooManyPayees)
        }

        // Copied one at a time, because a Vec's elements are not checked until
        // they are read: a muxed address among them would be stored as it is
        // and never match, or fail every payment after it.
        let mut payees = Vec::new(e);
        for payee in install_params.payees.try_iter() {
            let Ok(payee) = payee else {
                panic_with_error!(e, PayeePolicyError::InvalidPayee)
            };
            if payees.contains(&payee) {
                panic_with_error!(e, PayeePolicyError::AlreadyListed)
            }
            payees.push_back(payee);
        }
        e.storage().persistent().set(&key, &payees);

        PayeePolicyInstalled {
            smart_account,
            context_rule_id: context_rule.id,
        }
        .publish(e);
    }

    fn uninstall(e: &Env, context_rule: ContextRule, smart_account: Address) {
        smart_account.require_auth();

        let key = Key::Payees(smart_account.clone(), context_rule.id);
        if !e.storage().persistent().has(&key) {
            panic_with_error!(e, PayeePolicyError::NotInstalled)
        }
        e.storage().persistent().remove(&key);

        PayeePolicyUninstalled {
            smart_account,
            context_rule_id: context_rule.id,
        }
        .publish(e);
    }
}

#[contractimpl]
impl PayeePolicy {
    /// Whom a smart account's rule may pay.
    pub fn get_payees(e: &Env, context_rule_id: u32, smart_account: Address) -> Vec<Address> {
        load(e, context_rule_id, &smart_account)
    }

    /// Adds a payee to a rule's list. Only the smart account itself can.
    pub fn add_payee(e: &Env, payee: Address, context_rule_id: u32, smart_account: Address) {
        smart_account.require_auth();

        let mut payees = load(e, context_rule_id, &smart_account);
        if payees.contains(&payee) {
            panic_with_error!(e, PayeePolicyError::AlreadyListed)
        }
        if payees.len() >= MAX_PAYEES {
            panic_with_error!(e, PayeePolicyError::TooManyPayees)
        }
        payees.push_back(payee.clone());
        e.storage().persistent().set(
            &Key::Payees(smart_account.clone(), context_rule_id),
            &payees,
        );

        PayeeAdded {
            smart_account,
            context_rule_id,
            payee,
        }
        .publish(e);
    }

    /// Takes a payee off a rule's list. Only the smart account itself can.
    pub fn remove_payee(e: &Env, payee: Address, context_rule_id: u32, smart_account: Address) {
        smart_account.require_auth();

        let mut payees = load(e, context_rule_id, &smart_account);
        let Some(at) = payees.first_index_of(&payee) else {
            panic_with_error!(e, PayeePolicyError::PayeeNotListed)
        };
        payees.remove(at);
        e.storage().persistent().set(
            &Key::Payees(smart_account.clone(), context_rule_id),
            &payees,
        );

        PayeeRemoved {
            smart_account,
            context_rule_id,
            payee,
        }
        .publish(e);
    }
}

/// Reads a rule's list, and keeps it alive for having been used.
fn load(e: &Env, context_rule_id: u32, smart_account: &Address) -> Vec<Address> {
    let key = Key::Payees(smart_account.clone(), context_rule_id);
    let Some(payees) = e.storage().persistent().get(&key) else {
        panic_with_error!(e, PayeePolicyError::NotInstalled)
    };
    e.storage()
        .persistent()
        .extend_ttl(&key, RENEW_BELOW, KEEP_LEDGERS);
    payees
}

/// Reads one argument of the call being authorised, refusing the call when it
/// is not what `transfer` takes.
fn argument<T: TryFromVal<Env, Val>>(e: &Env, args: &Vec<Val>, at: u32) -> T {
    match args.get(at).map(|value| T::try_from_val(e, &value)) {
        Some(Ok(value)) => value,
        _ => panic_with_error!(e, PayeePolicyError::NotAllowed),
    }
}
