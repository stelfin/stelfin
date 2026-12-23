#![no_std]

//! OpenZeppelin's `simple_threshold` policy, deployed as a contract of its own:
//! a context rule it is attached to passes only when at least N of the rule's
//! signers have signed.
//!
//! This is OpenZeppelin's `examples/multisig-smart-account/threshold-policy`
//! at v0.8.0, unchanged in behaviour. Its state is kept per smart account and
//! per rule (`simple_threshold`'s storage is keyed by both), so one deployment
//! serves every treasury that points a rule at it.
//!
//! The policy is not told when its rule's signers change: see the warning in
//! `stellar_accounts::policies::simple_threshold`. A rule's threshold has to be
//! set again, by the account, when its members change.

use soroban_sdk::{auth::Context, contract, contractimpl, Address, Env, Vec};
use stellar_accounts::{
    policies::{simple_threshold, Policy},
    smart_account::{ContextRule, Signer},
};

#[contract]
pub struct ThresholdPolicy;

#[contractimpl]
impl Policy for ThresholdPolicy {
    type AccountParams = simple_threshold::SimpleThresholdAccountParams;

    fn enforce(
        e: &Env,
        context: Context,
        authenticated_signers: Vec<Signer>,
        context_rule: ContextRule,
        smart_account: Address,
    ) {
        simple_threshold::enforce(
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
        simple_threshold::install(e, &install_params, &context_rule, &smart_account)
    }

    fn uninstall(e: &Env, context_rule: ContextRule, smart_account: Address) {
        simple_threshold::uninstall(e, &context_rule, &smart_account)
    }
}

#[contractimpl]
impl ThresholdPolicy {
    /// The threshold a smart account's rule is held to.
    pub fn get_threshold(e: &Env, context_rule_id: u32, smart_account: Address) -> u32 {
        simple_threshold::get_threshold(e, context_rule_id, &smart_account)
    }

    /// Sets a rule's threshold. Only the smart account itself can, which means
    /// only by passing one of its own rules.
    pub fn set_threshold(
        e: &Env,
        threshold: u32,
        context_rule: ContextRule,
        smart_account: Address,
    ) {
        simple_threshold::set_threshold(e, threshold, &context_rule, &smart_account)
    }
}
