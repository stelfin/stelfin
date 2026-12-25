#![no_std]

//! On testnet, and not audited: a treasury held by a smart account built
//! from OpenZeppelin `stellar-accounts` 0.8.0, following its
//! `examples/multisig-smart-account/account`.
//!
//! The treasury's members are `Delegated` signers: each is an ordinary Stellar
//! address, a member's existing wallet, which authorises the account's check
//! with its own signature. The constructor writes the `Default` rule, which
//! matches every call the account authorises, and attaches a threshold policy
//! to it. So moving money out of the account and changing the account's own
//! rules both need the threshold.
//!
//! It then writes one [`PayRule`] for each asset it is given: a narrower rule
//! under which fewer members can pay, up to a rolling limit, and only listed
//! payees when there is a list. That is what stelfin's approval policy compiles
//! to (`AssetRules` in `contracts/smartaccount`). They are written in the
//! transaction that creates the account, so there is no moment at which the
//! account exists without its rules, and whoever sends that transaction has no
//! say in the account afterwards.
//!
//! What this does not do, on purpose: it has no hold and no second tier (see
//! docs/architecture.md, "On chain, for a smart-account treasury"), no
//! `execute` entry point, and no upgrade path.

// `#[contractimpl(contracttrait)]` writes out the trait's methods here, naming
// their argument types unqualified, so those types have to be in scope.
use soroban_sdk::{
    auth::{Context, CustomAccountInterface},
    contract, contractimpl, contracttype,
    crypto::Hash,
    map, Address, BytesN, Env, IntoVal, Map, String, Val, Vec,
};
use stellar_accounts::{
    policies::{
        simple_threshold::SimpleThresholdAccountParams, spending_limit::SpendingLimitAccountParams,
    },
    smart_account::{
        self, AuthDigestPreimage, AuthPayload, ContextRule, ContextRuleType, Signer, SmartAccount,
        SmartAccountError,
    },
};

#[cfg(test)]
mod test;

/// The policy contracts a treasury's rules point at. Each is deployed once and
/// serves any number of treasuries, because its state is kept per account.
#[contracttype]
#[derive(Clone, Debug, Eq, PartialEq)]
pub struct Policies {
    pub payees: Address,
    pub spending: Address,
    pub threshold: Address,
}

/// What `threshold` members may pay in one asset without the rest: `limit` in
/// total over any `period_ledgers` ledgers.
#[contracttype]
#[derive(Clone, Debug, Eq, PartialEq)]
pub struct PayRule {
    /// The asset's contract. The rule covers calls to it and nothing else.
    pub asset: Address,
    pub limit: i128,
    /// The only addresses it may pay. `None` is anybody, and an empty list is
    /// nobody.
    pub payees: Option<Vec<Address>>,
    pub period_ledgers: u32,
    pub threshold: u32,
}

/// What `payee-policy` is installed with. Declared here because depending on
/// that crate would link its contract's entry points into this one. The test
/// `a_listed_payee_is_paid_by_one_member` fails if the two drift apart.
#[contracttype]
#[derive(Clone, Debug, Eq, PartialEq)]
pub struct PayeePolicyAccountParams {
    pub payees: Vec<Address>,
}

#[contract]
pub struct TreasuryAccount;

#[contractimpl]
impl TreasuryAccount {
    /// Creates the treasury: `members` as delegated signers of one `Default`
    /// rule, held to `threshold` of them, and one more rule for each of `rules`,
    /// in order. The `Default` rule is number 0 and `rules` are 1 and up.
    ///
    /// A threshold of zero, or above the number of members, is refused by the
    /// policy when it is installed, as is a limit or a window of zero, and
    /// nothing is created.
    pub fn __constructor(
        e: &Env,
        members: Vec<Address>,
        threshold: u32,
        policies: Policies,
        rules: Vec<PayRule>,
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
            &map![e, (policies.threshold.clone(), params.into_val(e))],
        );

        for rule in rules.iter() {
            let threshold = SimpleThresholdAccountParams {
                threshold: rule.threshold,
            };
            let spending = SpendingLimitAccountParams {
                spending_limit: rule.limit,
                period_ledgers: rule.period_ledgers,
            };
            let mut attached: Map<Address, Val> = map![
                e,
                (policies.threshold.clone(), threshold.into_val(e)),
                (policies.spending.clone(), spending.into_val(e)),
            ];
            if let Some(payees) = rule.payees {
                attached.set(
                    policies.payees.clone(),
                    PayeePolicyAccountParams { payees }.into_val(e),
                );
            }
            smart_account::add_context_rule(
                e,
                &ContextRuleType::CallContract(rule.asset),
                &String::from_str(e, "pay"),
                None,
                &signers,
                &attached,
            );
        }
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
