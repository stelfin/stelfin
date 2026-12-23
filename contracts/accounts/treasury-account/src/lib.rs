#![no_std]

//! A spike, not a deployed contract: a treasury held by a smart account built
//! from OpenZeppelin `stellar-accounts` 0.8.0, following its
//! `examples/multisig-smart-account/account`.
//!
//! The treasury's members are `Delegated` signers: each is an ordinary Stellar
//! address, a member's existing wallet, which authorises the account's check
//! with its own signature. The constructor writes one rule, `Default`, which
//! matches every call the account authorises, and attaches a threshold policy
//! to it. So moving money out of the account and changing the account's own
//! rules both need the threshold.
//!
//! What this does not do yet, on purpose: it has no tiers, payee list or hold
//! (see docs/architecture.md, "On chain, for a smart-account treasury"), no
//! `execute` entry point, and no upgrade path.

// `#[contractimpl(contracttrait)]` writes out the trait's methods here, naming
// their argument types unqualified, so those types have to be in scope.
use soroban_sdk::{
    auth::{Context, CustomAccountInterface},
    contract, contractimpl,
    crypto::Hash,
    map, Address, BytesN, Env, IntoVal, Map, String, Val, Vec,
};
use stellar_accounts::{
    policies::simple_threshold::SimpleThresholdAccountParams,
    smart_account::{
        self, AuthDigestPreimage, AuthPayload, ContextRule, ContextRuleType, Signer, SmartAccount,
        SmartAccountError,
    },
};

#[cfg(test)]
mod test;

#[contract]
pub struct TreasuryAccount;

#[contractimpl]
impl TreasuryAccount {
    /// Creates the treasury: `members` as delegated signers of one `Default`
    /// rule, held to `threshold` of them by `threshold_policy`, a deployed
    /// [`threshold-policy`] contract that any number of treasuries can share.
    ///
    /// A threshold of zero, or above the number of members, is refused by the
    /// policy when it is installed, and nothing is created.
    pub fn __constructor(
        e: &Env,
        members: Vec<Address>,
        threshold: u32,
        threshold_policy: Address,
    ) {
        let mut signers = Vec::new(e);
        for member in members.iter() {
            signers.push_back(Signer::Delegated(member));
        }
        let params = SimpleThresholdAccountParams { threshold };
        smart_account::add_context_rule(
            e,
            &ContextRuleType::Default,
            &String::from_str(e, "members"),
            None,
            &signers,
            &map![e, (threshold_policy, params.into_val(e))],
        );
    }
}

#[contractimpl]
impl CustomAccountInterface for TreasuryAccount {
    type Error = SmartAccountError;
    type Signature = AuthPayload;

    fn __check_auth(
        e: Env,
        signature_payload: Hash<32>,
        signatures: AuthPayload,
        auth_contexts: Vec<Context>,
    ) -> Result<(), Self::Error> {
        smart_account::do_check_auth(&e, &signature_payload, &signatures, &auth_contexts)
    }
}

// Rules, signers and policies are managed through OpenZeppelin's defaults, each
// of which needs the account's own authorisation, and so the threshold.
#[contractimpl(contracttrait)]
impl SmartAccount for TreasuryAccount {}
