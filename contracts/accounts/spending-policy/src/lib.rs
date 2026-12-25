#![no_std]

//! OpenZeppelin's `spending_limit` policy, deployed as a contract of its own: a
//! `CallContract(token)` rule it is attached to can `transfer` at most so much
//! of that token, in total, over the last so many ledgers.
//!
//! This is OpenZeppelin's `examples/multisig-smart-account/spending-limit-policy`
//! at v0.8.0, unchanged in behaviour. Its state is kept per smart account and
//! per rule, so one deployment serves every treasury that points a rule at it.
//!
//! It counts one signer and no more, and it does not look at who is paid. A
//! treasury's rule carries `threshold-policy` and `payee-policy` beside it.

use soroban_sdk::{auth::Context, contract, contractimpl, Address, Env, Vec};
use stellar_accounts::{
    policies::{
        spending_limit::{self, SpendingLimitData},
        Policy,
    },
    smart_account::{ContextRule, Signer},
};

#[contract]
pub struct SpendingPolicy;

#[contractimpl]
impl Policy for SpendingPolicy {
    type AccountParams = spending_limit::SpendingLimitAccountParams;

    fn enforce(
        e: &Env,
        context: Context,
        authenticated_signers: Vec<Signer>,
        context_rule: ContextRule,
        smart_account: Address,
    ) {
        spending_limit::enforce(
            e,
            &context,
            &authenticated_signers,
            &context_rule,
            &smart_account,
        )
    }

    fn install(
        e: &Env,
        install_params: Self::AccountParams,
        context_rule: ContextRule,
        smart_account: Address,
    ) {
        spending_limit::install(e, &install_params, &context_rule, &smart_account)
    }

    fn uninstall(e: &Env, context_rule: ContextRule, smart_account: Address) {
        spending_limit::uninstall(e, &context_rule, &smart_account)
    }
}

#[contractimpl]
impl SpendingPolicy {
    /// A rule's limit, its window, and what it has paid out inside it.
    pub fn get_spending_limit_data(
        e: &Env,
        context_rule_id: u32,
        smart_account: Address,
    ) -> SpendingLimitData {
        spending_limit::get_spending_limit_data(e, context_rule_id, &smart_account)
    }

    /// Sets a rule's limit. Only the smart account itself can, which means only
    /// by passing one of its own rules.
    pub fn set_spending_limit(
        e: &Env,
        spending_limit: i128,
        context_rule: ContextRule,
        smart_account: Address,
    ) {
        spending_limit::set_spending_limit(e, spending_limit, &context_rule, &smart_account)
    }
}
