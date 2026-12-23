//! A two-of-two treasury, signed for the way the network would see it: real
//! authorisation entries, not `mock_all_auths`, so that the account's own
//! `__check_auth`, its rule and its threshold policy all run.
//!
//! A member's wallet is stood in for by a contract account that approves what
//! it is asked to. A real member's wallet is an ordinary Stellar account that
//! signs the same entry with its key; what is under test here is whether the
//! treasury asks for it, not how the wallet answers.

extern crate std;

use soroban_sdk::{
    auth::{Context, CustomAccountInterface},
    contract, contractimpl,
    crypto::Hash,
    map,
    testutils::{Address as _, Ledger as _},
    token, vec,
    xdr::{
        Hash as XdrHash, HashIdPreimage, HashIdPreimageSorobanAuthorization, InvokeContractArgs,
        Limits, ScVal, SorobanAddressCredentials, SorobanAuthorizationEntry,
        SorobanAuthorizedFunction, SorobanAuthorizedInvocation, SorobanCredentials, VecM, WriteXdr,
    },
    Address, Bytes, BytesN, Env, IntoVal, TryFromVal, Val, Vec,
};
use stellar_accounts::smart_account::{AuthDigestPreimage, AuthPayload, Signer, SmartAccountError};
use threshold_policy::{ThresholdPolicy, ThresholdPolicyClient};

use crate::{TreasuryAccount, TreasuryAccountClient};

const ACCOUNT_NONCE: i64 = 1;
const WALLET_NONCE: i64 = 2;
const EXPIRES: u32 = 100;
/// The one rule the constructor writes.
const MEMBERS_RULE: u32 = 0;

#[contract]
struct Wallet;

#[contractimpl]
impl CustomAccountInterface for Wallet {
    type Error = SmartAccountError;
    type Signature = Val;

    fn __check_auth(
        _e: Env,
        _signature_payload: Hash<32>,
        _signature: Val,
        _auth_contexts: Vec<Context>,
    ) -> Result<(), Self::Error> {
        Ok(())
    }
}

struct Treasury {
    env: Env,
    account: Address,
    members: std::vec::Vec<Address>,
    policy: Address,
    token: Address,
}

fn to_scval<T: IntoVal<Env, Val>>(e: &Env, value: T) -> ScVal {
    ScVal::try_from_val(e, &value.into_val(e)).unwrap()
}

fn call(contract: &Address, name: &str, args: std::vec::Vec<ScVal>) -> SorobanAuthorizedInvocation {
    SorobanAuthorizedInvocation {
        function: SorobanAuthorizedFunction::ContractFn(InvokeContractArgs {
            contract_address: contract.into(),
            function_name: name.try_into().unwrap(),
            args: args.try_into().unwrap(),
        }),
        sub_invocations: VecM::default(),
    }
}

/// What the account's entry commits to, as the network computes it.
fn signature_payload(e: &Env, invocation: &SorobanAuthorizedInvocation) -> BytesN<32> {
    let preimage = HashIdPreimage::SorobanAuthorization(HashIdPreimageSorobanAuthorization {
        network_id: XdrHash(e.ledger().get().network_id),
        nonce: ACCOUNT_NONCE,
        signature_expiration_ledger: EXPIRES,
        invocation: invocation.clone(),
    });
    let xdr = preimage.to_xdr(Limits::none()).unwrap();
    e.crypto().sha256(&Bytes::from_slice(e, &xdr)).to_bytes()
}

fn entry(
    address: &Address,
    nonce: i64,
    signature: ScVal,
    root_invocation: SorobanAuthorizedInvocation,
) -> SorobanAuthorizationEntry {
    SorobanAuthorizationEntry {
        credentials: SorobanCredentials::Address(SorobanAddressCredentials {
            address: address.into(),
            nonce,
            signature_expiration_ledger: EXPIRES,
            signature,
        }),
        root_invocation,
    }
}

impl Treasury {
    /// A treasury of `members` new wallets held to `threshold` of them, on its
    /// own threshold policy, holding 1,000 of a test token.
    fn new(members: usize, threshold: u32) -> Self {
        let env = Env::default();
        let policy = env.register(ThresholdPolicy, ());
        Self::on(env, policy, members, threshold)
    }

    /// The same, on a threshold policy that is already deployed.
    fn on(env: Env, policy: Address, members: usize, threshold: u32) -> Self {
        let members: std::vec::Vec<Address> =
            (0..members).map(|_| env.register(Wallet, ())).collect();
        let account = env.register(
            TreasuryAccount,
            (Vec::from_slice(&env, &members), threshold, policy.clone()),
        );
        let token = env
            .register_stellar_asset_contract_v2(Address::generate(&env))
            .address();
        // Minting needs the issuer's authorisation, and only this once.
        env.mock_all_auths();
        token::StellarAssetClient::new(&env, &token).mint(&account, &1_000);
        env.set_auths(&[]);
        Treasury {
            env,
            account,
            members,
            policy,
            token,
        }
    }

    fn client(&self) -> TreasuryAccountClient<'_> {
        TreasuryAccountClient::new(&self.env, &self.account)
    }

    fn balance(&self, of: &Address) -> i128 {
        token::TokenClient::new(&self.env, &self.token).balance(of)
    }

    /// The entries that authorise `invocation` for the account: the account's
    /// own, naming `listed` as the signers it presents, and one from each
    /// wallet in `approving` for the account's check.
    fn authorise(
        &self,
        invocation: SorobanAuthorizedInvocation,
        listed: &[&Address],
        approving: &[&Address],
    ) {
        let e = &self.env;
        let mut signers = map![e];
        for member in listed {
            signers.set(Signer::Delegated((*member).clone()), Bytes::new(e));
        }
        let payload = AuthPayload {
            signers,
            context_rule_ids: vec![e, MEMBERS_RULE],
        };
        let preimage = AuthDigestPreimage {
            account: self.account.clone(),
            signature_payload: signature_payload(e, &invocation),
            context_rule_ids: vec![e, MEMBERS_RULE],
        };

        let mut entries = std::vec![entry(
            &self.account,
            ACCOUNT_NONCE,
            to_scval(e, payload),
            invocation
        )];
        for wallet in approving {
            entries.push(entry(
                wallet,
                WALLET_NONCE,
                ScVal::Void,
                call(
                    &self.account,
                    "__check_auth",
                    std::vec![to_scval(e, preimage.clone())],
                ),
            ));
        }
        e.set_auths(&entries);
    }

    /// Tries to move `amount` of the token out of the treasury to `to`, with
    /// the given members listed and approving.
    fn pay(&self, to: &Address, amount: i128, listed: &[&Address], approving: &[&Address]) -> bool {
        let e = &self.env;
        let invocation = call(
            &self.token,
            "transfer",
            std::vec![
                to_scval(e, self.account.clone()),
                to_scval(e, to.clone()),
                to_scval(e, amount)
            ],
        );
        self.authorise(invocation, listed, approving);
        token::TokenClient::new(e, &self.token)
            .try_transfer(&self.account, to, &amount)
            .is_ok()
    }
}

#[test]
fn the_constructor_writes_one_default_rule_of_the_members() {
    let t = Treasury::new(2, 2);
    let client = t.client();
    assert_eq!(client.get_context_rules_count(), 1);
    let rule = client.get_context_rule(&MEMBERS_RULE);
    assert_eq!(
        rule.context_type,
        stellar_accounts::smart_account::ContextRuleType::Default
    );
    assert_eq!(rule.valid_until, None);
    let expected: Vec<Signer> = Vec::from_iter(
        &t.env,
        t.members.iter().map(|m| Signer::Delegated(m.clone())),
    );
    assert_eq!(rule.signers, expected);
    assert_eq!(rule.policies, vec![&t.env, t.policy.clone()]);
    assert_eq!(
        ThresholdPolicyClient::new(&t.env, &t.policy).get_threshold(&MEMBERS_RULE, &t.account),
        2
    );
}

#[test]
fn two_of_two_pays_with_both_members() {
    let t = Treasury::new(2, 2);
    let (a, b) = (&t.members[0], &t.members[1]);
    let payee = Address::generate(&t.env);

    assert!(t.pay(&payee, 300, &[a, b], &[a, b]));
    assert_eq!(t.balance(&payee), 300);
    assert_eq!(t.balance(&t.account), 700);
}

#[test]
fn two_of_two_refuses_one_member() {
    let t = Treasury::new(2, 2);
    let (a, b) = (&t.members[0], &t.members[1]);
    let payee = Address::generate(&t.env);

    // One member, presenting only themselves.
    assert!(!t.pay(&payee, 300, &[a], &[a]));
    // Naming both, with only one of the two wallets approving: the other
    // member's entry is missing, so the account's check fails.
    assert!(!t.pay(&payee, 300, &[a, b], &[a]));
    assert_eq!(t.balance(&payee), 0);
    assert_eq!(t.balance(&t.account), 1_000);
}

#[test]
fn somebody_who_is_not_a_member_does_not_count() {
    let t = Treasury::new(2, 2);
    let a = &t.members[0];
    let stranger = t.env.register(Wallet, ());
    let payee = Address::generate(&t.env);

    assert!(!t.pay(&payee, 300, &[a, &stranger], &[a, &stranger]));
    assert_eq!(t.balance(&payee), 0);
}

#[test]
fn changing_the_rules_needs_the_threshold_too() {
    let t = Treasury::new(2, 2);
    let (a, b) = (&t.members[0], &t.members[1]);
    let newcomer = Signer::Delegated(t.env.register(Wallet, ()));
    let e = &t.env;
    let add = || {
        call(
            &t.account,
            "add_signer",
            std::vec![to_scval(e, MEMBERS_RULE), to_scval(e, newcomer.clone())],
        )
    };

    // One member cannot add a signer, which would otherwise let them make a
    // 2-of-3 they control half of.
    t.authorise(add(), &[a], &[a]);
    assert!(t.client().try_add_signer(&MEMBERS_RULE, &newcomer).is_err());
    assert_eq!(t.client().get_context_rule(&MEMBERS_RULE).signers.len(), 2);

    t.authorise(add(), &[a, b], &[a, b]);
    t.client().add_signer(&MEMBERS_RULE, &newcomer);
    assert_eq!(t.client().get_context_rule(&MEMBERS_RULE).signers.len(), 3);
    // OpenZeppelin's warning, seen from here: the threshold stays 2, so the
    // treasury is now two of three. Setting it again is a second change, and
    // needs the threshold as well.
    assert_eq!(
        ThresholdPolicyClient::new(e, &t.policy).get_threshold(&MEMBERS_RULE, &t.account),
        2
    );
}

#[test]
fn one_threshold_policy_serves_every_treasury() {
    let env = Env::default();
    let policy = env.register(ThresholdPolicy, ());
    let strict = Treasury::on(env.clone(), policy.clone(), 2, 2);
    let lenient = Treasury::on(env.clone(), policy.clone(), 2, 1);
    let thresholds = ThresholdPolicyClient::new(&env, &policy);
    assert_eq!(thresholds.get_threshold(&MEMBERS_RULE, &strict.account), 2);
    assert_eq!(thresholds.get_threshold(&MEMBERS_RULE, &lenient.account), 1);

    let payee = Address::generate(&env);
    let one = &lenient.members[0];
    assert!(lenient.pay(&payee, 100, &[one], &[one]));
    let one = &strict.members[0];
    assert!(!strict.pay(&payee, 100, &[one], &[one]));
    // Each treasury holds its own test token.
    assert_eq!(lenient.balance(&payee), 100);
    assert_eq!(strict.balance(&payee), 0);
}

#[test]
#[should_panic(expected = "Error(Contract, #3201)")]
fn a_threshold_above_the_members_is_refused() {
    Treasury::new(2, 3);
}

#[test]
#[should_panic(expected = "Error(Contract, #3201)")]
fn a_threshold_of_zero_is_refused() {
    Treasury::new(2, 0);
}

#[test]
#[should_panic(expected = "Error(Contract, #3010)")]
fn a_rule_holds_at_most_fifteen_members() {
    Treasury::new(16, 2);
}

/// What one treasury costs: the entries its constructor writes, at a few
/// sizes, and what a two-of-two payment reads. Not run by default; for the
/// pull request.
///
///   cargo test --manifest-path contracts/accounts/Cargo.toml -- --ignored --nocapture
#[test]
#[ignore]
fn report() {
    for members in [2usize, 3, 5, 15] {
        let env = Env::default();
        let policy = env.register(ThresholdPolicy, ());
        let wallets: std::vec::Vec<Address> =
            (0..members).map(|_| env.register(Wallet, ())).collect();
        env.register(
            TreasuryAccount,
            (Vec::from_slice(&env, &wallets), 2u32, policy),
        );
        let r = env.cost_estimate().resources();
        std::println!(
            "constructor, {members} members: writes {} entries ({} bytes), {} instructions",
            r.write_entries,
            r.write_bytes,
            r.instructions
        );
    }

    let t = Treasury::new(2, 2);
    let (a, b) = (&t.members[0], &t.members[1]);
    assert!(t.pay(&Address::generate(&t.env), 1, &[a, b], &[a, b]));
    let r = t.env.cost_estimate().resources();
    std::println!(
        "two-of-two transfer: footprint {} entries, writes {}, {} instructions",
        r.memory_read_entries + r.disk_read_entries,
        r.write_entries,
        r.instructions
    );
}
