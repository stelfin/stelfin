//! The policy on its own, for what each refusal is, and then attached to a
//! treasury's rule beside the policies it is meant to be used with, where the
//! account's own `__check_auth` decides.

extern crate std;

use soroban_sdk::{
    auth::{Context, ContractContext, ContractExecutable, CreateContractHostFnContext},
    contract, contractimpl, map,
    testutils::{
        storage::Persistent as _, Address as _, AuthorizedFunction, Events as _, Ledger as _,
        MuxedAddress as _,
    },
    token, vec, Address, Bytes, BytesN, Env, Error, Event as _, IntoVal, InvokeError, Map,
    MuxedAddress, String, Symbol, TryFromVal, Val, Vec,
};
use stellar_accounts::{
    policies::{
        simple_threshold::SimpleThresholdAccountParams,
        spending_limit::{self, SpendingLimitAccountParams},
        Policy,
    },
    smart_account::{AuthPayload, ContextRule, ContextRuleType, Signer, SmartAccountError},
};
use threshold_policy::ThresholdPolicy;
use treasury_account::{PayRule, Policies, TreasuryAccount, TreasuryAccountClient};

use crate::{
    Key, PayeeAdded, PayeePolicy, PayeePolicyAccountParams, PayeePolicyClient, PayeePolicyError,
    PayeePolicyInstalled, PayeePolicyUninstalled, PayeeRemoved, KEEP_LEDGERS, MAX_PAYEES,
};

/// OpenZeppelin's `spending_limit` as a contract, which is how a treasury would
/// attach it.
#[contract]
struct SpendingLimit;

#[contractimpl]
impl Policy for SpendingLimit {
    type AccountParams = SpendingLimitAccountParams;

    fn enforce(e: &Env, call: Context, signers: Vec<Signer>, rule: ContextRule, account: Address) {
        spending_limit::enforce(e, &call, &signers, &rule, &account)
    }

    fn install(e: &Env, params: Self::AccountParams, rule: ContextRule, account: Address) {
        spending_limit::install(e, &params, &rule, &account)
    }

    fn uninstall(e: &Env, rule: ContextRule, account: Address) {
        spending_limit::uninstall(e, &rule, &account)
    }
}

type Outcome<T> = Result<Result<T, soroban_sdk::ConversionError>, Result<Error, InvokeError>>;

#[track_caller]
fn refused<T: std::fmt::Debug>(got: Outcome<T>, want: PayeePolicyError) {
    match got {
        Err(Ok(error)) => assert_eq!(error, want.into()),
        other => panic!("{other:?}, want {want:?}"),
    }
}

fn addresses(e: &Env, n: u32) -> Vec<Address> {
    Vec::from_iter(e, (0..n).map(|_| Address::generate(e)))
}

fn call(e: &Env, contract: &Address, name: &str, args: Vec<Val>) -> Context {
    Context::Contract(ContractContext {
        contract: contract.clone(),
        fn_name: Symbol::new(e, name),
        args,
    })
}

/// The policy on its own, standing in for an account that calls it.
struct Alone {
    e: Env,
    policy: PayeePolicyClient<'static>,
    account: Address,
    token: Address,
    signers: Vec<Signer>,
}

impl Alone {
    fn new() -> Self {
        let e = Env::default();
        let id = e.register(PayeePolicy, ());
        Self::on(e, &id)
    }

    fn on(e: Env, policy: &Address) -> Self {
        e.mock_all_auths();
        Alone {
            policy: PayeePolicyClient::new(&e, policy),
            account: Address::generate(&e),
            token: Address::generate(&e),
            signers: vec![&e, Signer::Delegated(Address::generate(&e))],
            e,
        }
    }

    fn rule_of(&self, id: u32, context_type: ContextRuleType) -> ContextRule {
        ContextRule {
            id,
            context_type,
            name: String::from_str(&self.e, "payments"),
            signers: self.signers.clone(),
            signer_ids: vec![&self.e, 0],
            policies: vec![&self.e, self.policy.address.clone()],
            policy_ids: vec![&self.e, 0],
            valid_until: None,
        }
    }

    fn rule(&self) -> ContextRule {
        self.rule_of(1, ContextRuleType::CallContract(self.token.clone()))
    }

    fn install(&self, payees: &Vec<Address>) {
        self.policy
            .install(&params(payees), &self.rule(), &self.account);
    }

    fn transfer(&self, from: Val, to: Val, amount: Val) -> Context {
        call(
            &self.e,
            &self.token,
            "transfer",
            vec![&self.e, from, to, amount],
        )
    }

    /// The transfer an ordinary payment makes.
    fn paying(&self, to: impl IntoVal<Env, Val>, amount: i128) -> Context {
        self.transfer(
            self.account.to_val(),
            to.into_val(&self.e),
            amount.into_val(&self.e),
        )
    }

    fn enforce(&self, context: &Context) -> Outcome<()> {
        self.policy
            .try_enforce(context, &self.signers, &self.rule(), &self.account)
    }
}

fn params(payees: &Vec<Address>) -> PayeePolicyAccountParams {
    PayeePolicyAccountParams {
        payees: payees.clone(),
    }
}

#[test]
fn a_listed_payee_is_allowed_and_anybody_else_refused() {
    let t = Alone::new();
    let payees = addresses(&t.e, 3);
    t.install(&payees);

    for payee in payees.iter() {
        assert!(t.enforce(&t.paying(payee, 100)).is_ok());
    }
    let stranger = Address::generate(&t.e);
    refused(
        t.enforce(&t.paying(stranger, 100)),
        PayeePolicyError::PayeeNotListed,
    );
}

#[test]
fn an_empty_list_is_nobody() {
    let t = Alone::new();
    t.install(&vec![&t.e]);
    refused(
        t.enforce(&t.paying(Address::generate(&t.e), 1)),
        PayeePolicyError::PayeeNotListed,
    );
}

/// Everything else the token can be asked to do, by the names the Stellar Asset
/// Contract gives them, each with a listed payee where it takes an address.
#[test]
fn no_other_function_of_the_token_is_allowed() {
    let t = Alone::new();
    let payee = Address::generate(&t.e);
    t.install(&vec![&t.e, payee.clone()]);

    let e = &t.e;
    let (account, to, amount) = (t.account.to_val(), payee.to_val(), 5i128.into_val(e));
    for (name, args) in [
        ("approve", vec![e, account, to, amount, 1_000u32.into()]),
        ("burn", vec![e, account, amount]),
        ("burn_from", vec![e, account, to, amount]),
        ("transfer_from", vec![e, account, account, to, amount]),
        ("mint", vec![e, to, amount]),
        ("clawback", vec![e, to, amount]),
        ("set_admin", vec![e, to]),
        // The arguments of a transfer do not make it one.
        ("approve", vec![e, account, to, amount]),
    ] {
        refused(
            t.enforce(&call(e, &t.token, name, args)),
            PayeePolicyError::NotAllowed,
        );
    }
}

#[test]
fn only_a_well_formed_transfer_from_the_account_is_allowed() {
    let t = Alone::new();
    let e = &t.e;
    let payee = Address::generate(e);
    t.install(&vec![e, payee.clone()]);

    let (from, to) = (t.account.to_val(), payee.to_val());
    let amount: Val = 5i128.into_val(e);
    let elsewhere = Address::generate(e);
    let muxed_from = MuxedAddress::generate(e).to_val();
    for (what, context) in [
        (
            "somebody else's money",
            t.transfer(elsewhere.to_val(), to, amount),
        ),
        ("a muxed sender", t.transfer(muxed_from, to, amount)),
        (
            "another token",
            call(e, &elsewhere, "transfer", vec![e, from, to, amount]),
        ),
        (
            "too few arguments",
            call(e, &t.token, "transfer", vec![e, from, to]),
        ),
        (
            "too many arguments",
            call(e, &t.token, "transfer", vec![e, from, to, amount, amount]),
        ),
        (
            "a payee that is no address",
            t.transfer(from, amount, amount),
        ),
        (
            "an amount that is no i128",
            t.transfer(from, to, 5u32.into()),
        ),
        ("a negative amount", t.paying(payee.clone(), -1)),
        (
            "a deployment",
            Context::CreateContractHostFn(CreateContractHostFnContext {
                executable: ContractExecutable::Wasm(BytesN::from_array(e, &[0; 32])),
                salt: BytesN::from_array(e, &[0; 32]),
            }),
        ),
    ] {
        std::println!("{what}");
        refused(t.enforce(&context), PayeePolicyError::NotAllowed);
    }
}

/// A policy that passes with nobody signing lets anybody pay, when it is the
/// only one on its rule.
#[test]
fn somebody_has_to_have_signed() {
    let t = Alone::new();
    let payee = Address::generate(&t.e);
    t.install(&vec![&t.e, payee.clone()]);
    refused(
        t.policy
            .try_enforce(&t.paying(payee, 1), &vec![&t.e], &t.rule(), &t.account),
        PayeePolicyError::NotAllowed,
    );
}

/// The arguments the policy sees for a payment to a muxed address are taken
/// from a real token's own request for authorisation, not made up here.
#[test]
fn a_muxed_address_is_the_account_under_it() {
    let mut t = Alone::new();
    let asset =
        t.e.register_stellar_asset_contract_v2(Address::generate(&t.e));
    t.token = asset.address();
    token::StellarAssetClient::new(&t.e, &t.token).mint(&t.account, &1_000);

    // The asset's issuer, because it is a classic account, which is what a
    // muxed address is of, and one that needs no trustline to be paid.
    let listed = asset.issuer().address();
    t.install(&vec![&t.e, listed.clone()]);

    let seen = |to: &MuxedAddress| {
        token::TokenClient::new(&t.e, &t.token).transfer(&t.account, to, &10);
        let auths = t.e.auths();
        let (_, asked) = auths.first().unwrap();
        let AuthorizedFunction::Contract((contract, name, args)) = &asked.function else {
            panic!("not a call")
        };
        assert_eq!(name, &Symbol::new(&t.e, "transfer"));
        Context::Contract(ContractContext {
            contract: contract.clone(),
            fn_name: name.clone(),
            args: args.clone(),
        })
    };
    for id in [0, 7, u64::MAX] {
        assert!(t.enforce(&seen(&MuxedAddress::new(&listed, id))).is_ok());
    }
    assert!(t.enforce(&seen(&listed.clone().into())).is_ok());

    t.policy.remove_payee(&listed, &1, &t.account);
    refused(
        t.enforce(&seen(&MuxedAddress::new(&listed, 7))),
        PayeePolicyError::PayeeNotListed,
    );
}

#[test]
fn only_a_rule_for_one_contract_can_have_a_list() {
    let t = Alone::new();
    let payees = params(&addresses(&t.e, 1));
    for context_type in [
        ContextRuleType::Default,
        ContextRuleType::CreateContract(BytesN::from_array(&t.e, &[1; 32])),
    ] {
        refused(
            t.policy
                .try_install(&payees, &t.rule_of(1, context_type), &t.account),
            PayeePolicyError::OnlyCallContractAllowed,
        );
    }
}

#[test]
fn a_list_is_checked_when_it_is_installed() {
    let t = Alone::new();
    let e = &t.e;
    let rule = t.rule();
    let install = |payees: &Vec<Address>| t.policy.try_install(&params(payees), &rule, &t.account);

    let mut twice = addresses(e, 2);
    twice.push_back(twice.get_unchecked(0));
    refused(install(&twice), PayeePolicyError::AlreadyListed);
    refused(
        install(&addresses(e, MAX_PAYEES + 1)),
        PayeePolicyError::TooManyPayees,
    );
    // Not something the types here allow, and something a transaction can hold.
    let muxed: Vec<Val> = vec![e, MuxedAddress::generate(e).to_val()];
    let muxed = Vec::<Address>::try_from_val(e, &muxed.to_val()).unwrap();
    refused(install(&muxed), PayeePolicyError::InvalidPayee);

    let payees = addresses(e, 2);
    assert!(install(&payees).is_ok());
    refused(install(&payees), PayeePolicyError::AlreadyInstalled);
}

#[test]
fn payees_are_added_and_removed() {
    let t = Alone::new();
    let e = &t.e;
    let (first, second) = (Address::generate(e), Address::generate(e));
    let (id, account) = (1u32, &t.account);

    t.install(&vec![e, first.clone()]);
    assert_eq!(
        e.events().all().filter_by_contract(&t.policy.address),
        [PayeePolicyInstalled {
            smart_account: account.clone(),
            context_rule_id: id,
        }
        .to_xdr(e, &t.policy.address)]
    );

    t.policy.add_payee(&second, &id, account);
    assert_eq!(
        e.events().all().filter_by_contract(&t.policy.address),
        [PayeeAdded {
            smart_account: account.clone(),
            context_rule_id: id,
            payee: second.clone(),
        }
        .to_xdr(e, &t.policy.address)]
    );
    assert!(t.enforce(&t.paying(second.clone(), 1)).is_ok());
    // Nor does a payment publish anything: the token's own event says enough.
    assert_eq!(
        e.events().all().filter_by_contract(&t.policy.address),
        std::vec::Vec::<soroban_sdk::xdr::ContractEvent>::new()
    );
    refused(
        t.policy.try_add_payee(&second, &id, account),
        PayeePolicyError::AlreadyListed,
    );

    t.policy.remove_payee(&first, &id, account);
    assert_eq!(
        e.events().all().filter_by_contract(&t.policy.address),
        [PayeeRemoved {
            smart_account: account.clone(),
            context_rule_id: id,
            payee: first.clone(),
        }
        .to_xdr(e, &t.policy.address)]
    );
    refused(
        t.enforce(&t.paying(first.clone(), 1)),
        PayeePolicyError::PayeeNotListed,
    );
    refused(
        t.policy.try_remove_payee(&first, &id, account),
        PayeePolicyError::PayeeNotListed,
    );
    assert_eq!(t.policy.get_payees(&id, account), vec![e, second]);
}

#[test]
fn a_full_list_works_and_takes_no_more() {
    let t = Alone::new();
    let payees = addresses(&t.e, MAX_PAYEES);
    t.install(&payees);
    assert!(t.enforce(&t.paying(payees.last_unchecked(), 1)).is_ok());
    refused(
        t.policy
            .try_add_payee(&Address::generate(&t.e), &1, &t.account),
        PayeePolicyError::TooManyPayees,
    );
    t.policy
        .remove_payee(&payees.first_unchecked(), &1, &t.account);
    t.policy.add_payee(&Address::generate(&t.e), &1, &t.account);
}

#[test]
fn uninstalling_clears_the_list() {
    let t = Alone::new();
    let payee = Address::generate(&t.e);
    let (rule, key) = (t.rule(), Key::Payees(t.account.clone(), 1));
    let stored = || {
        t.e.as_contract(&t.policy.address, || t.e.storage().persistent().has(&key))
    };

    t.install(&vec![&t.e, payee.clone()]);
    assert!(stored());
    t.policy.uninstall(&rule, &t.account);
    assert_eq!(
        t.e.events().all().filter_by_contract(&t.policy.address),
        [PayeePolicyUninstalled {
            smart_account: t.account.clone(),
            context_rule_id: 1,
        }
        .to_xdr(&t.e, &t.policy.address)]
    );
    assert!(!stored());

    refused(
        t.enforce(&t.paying(payee.clone(), 1)),
        PayeePolicyError::NotInstalled,
    );
    refused(
        t.policy.try_uninstall(&rule, &t.account),
        PayeePolicyError::NotInstalled,
    );
    refused(
        t.policy.try_add_payee(&payee, &1, &t.account),
        PayeePolicyError::NotInstalled,
    );
    // And the rule can be given a new list, with nothing left of the old one.
    t.install(&vec![&t.e]);
    assert_eq!(t.policy.get_payees(&1, &t.account).len(), 0);
}

#[test]
fn lists_are_kept_apart_by_account_and_by_rule() {
    let ours = Alone::new();
    let theirs = Alone::on(ours.e.clone(), &ours.policy.address);
    let (a, b, c) = (
        Address::generate(&ours.e),
        Address::generate(&ours.e),
        Address::generate(&ours.e),
    );
    // Both under rule 1, as two new treasuries' would be.
    ours.install(&vec![&ours.e, a.clone()]);
    theirs.install(&vec![&ours.e, b.clone()]);
    let second = ours.rule_of(2, ContextRuleType::CallContract(ours.token.clone()));
    ours.policy
        .install(&params(&vec![&ours.e, c.clone()]), &second, &ours.account);

    refused(
        ours.enforce(&ours.paying(b.clone(), 1)),
        PayeePolicyError::PayeeNotListed,
    );
    refused(
        ours.enforce(&ours.paying(c.clone(), 1)),
        PayeePolicyError::PayeeNotListed,
    );
    refused(
        theirs.enforce(&theirs.paying(a.clone(), 1)),
        PayeePolicyError::PayeeNotListed,
    );

    // Changing or removing one leaves the others as they were.
    ours.policy.add_payee(&b, &1, &ours.account);
    ours.policy.remove_payee(&a, &1, &ours.account);
    ours.policy.uninstall(&second, &ours.account);
    assert_eq!(
        ours.policy.get_payees(&1, &ours.account),
        vec![&ours.e, b.clone()]
    );
    assert_eq!(
        theirs.policy.get_payees(&1, &theirs.account),
        vec![&ours.e, b]
    );
}

/// Every call that touches a list, made by somebody else for an account that
/// has not agreed to it, and then with the account agreeing to nothing at all.
#[test]
fn only_the_account_can_touch_its_list() {
    let t = Alone::new();
    let payee = Address::generate(&t.e);
    let payees = vec![&t.e, payee.clone()];
    t.install(&payees);
    let other = t.rule_of(2, ContextRuleType::CallContract(t.token.clone()));
    let attacker = Address::generate(&t.e);

    t.e.set_auths(&[]);
    let p = &t.policy;
    assert!(p.try_add_payee(&attacker, &1, &t.account).is_err());
    assert!(p.try_remove_payee(&payee, &1, &t.account).is_err());
    assert!(p.try_uninstall(&t.rule(), &t.account).is_err());
    assert!(p.try_install(&params(&payees), &other, &t.account).is_err());
    assert!(t.enforce(&t.paying(payee, 1)).is_err());
    assert_eq!(p.get_payees(&1, &t.account), payees);

    // With authorisation back, it is the account's that is asked for.
    t.e.mock_all_auths();
    p.add_payee(&attacker, &1, &t.account);
    let auths = t.e.auths();
    assert_eq!(auths.len(), 1);
    assert_eq!(auths[0].0, t.account);
}

#[test]
fn using_a_list_keeps_it_alive() {
    let t = Alone::new();
    let payee = Address::generate(&t.e);
    t.install(&vec![&t.e, payee.clone()]);
    let key = Key::Payees(t.account.clone(), 1);
    let left = || {
        t.e.as_contract(&t.policy.address, || {
            t.e.storage().persistent().get_ttl(&key)
        })
    };
    assert!(t.enforce(&t.paying(payee.clone(), 1)).is_ok());
    assert!(left() >= KEEP_LEDGERS);
    // Most of the way through that, one payment renews all of it.
    let passing = left() - 1_000;
    t.e.ledger().with_mut(|l| l.sequence_number += passing);
    assert!(t.enforce(&t.paying(payee, 1)).is_ok());
    assert!(left() >= KEEP_LEDGERS);
}

/// A two-of-two treasury with a rule for one token, held to a threshold of two,
/// a payee list and a spending limit of 1,000.
struct Treasury {
    e: Env,
    account: TreasuryAccountClient<'static>,
    payees: PayeePolicyClient<'static>,
    members: Vec<Address>,
    token: Address,
    rule: u32,
}

impl Treasury {
    fn new(payees: &[&Address], e: &Env) -> Self {
        e.mock_all_auths();
        // Past the first window, as every real network is. Before it,
        // spending_limit forgets a payment within the ledger it was made in.
        e.ledger().with_mut(|l| l.sequence_number = 100_000);
        let threshold = e.register(ThresholdPolicy, ());
        let limit = e.register(SpendingLimit, ());
        let policy = e.register(PayeePolicy, ());
        let members = addresses(e, 2);
        // Created without rules of its own, and given this one afterwards.
        let deployed = Policies {
            // For rules with addresses on other chains, which this has none of.
            bridge: policy.clone(),
            payees: policy.clone(),
            spending: limit.clone(),
            threshold: threshold.clone(),
        };
        let account = TreasuryAccountClient::new(
            e,
            &e.register(
                TreasuryAccount,
                (members.clone(), 2u32, deployed, Vec::<PayRule>::new(e)),
            ),
        );
        let token = Address::generate(e);
        let listed = Vec::from_iter(e, payees.iter().map(|p| (*p).clone()));
        let policies: Map<Address, Val> = map![
            e,
            (
                threshold,
                SimpleThresholdAccountParams { threshold: 2 }.into_val(e)
            ),
            (policy.clone(), params(&listed).into_val(e)),
            (
                limit,
                SpendingLimitAccountParams {
                    spending_limit: 1_000,
                    period_ledgers: 17_280,
                }
                .into_val(e)
            )
        ];
        let rule = account.add_context_rule(
            &ContextRuleType::CallContract(token.clone()),
            &String::from_str(e, "payments"),
            &None,
            &Vec::from_iter(e, members.iter().map(Signer::Delegated)),
            &policies,
        );
        Treasury {
            e: e.clone(),
            account,
            payees: PayeePolicyClient::new(e, &policy),
            members,
            token,
            rule: rule.id,
        }
    }

    /// Whether the account authorises a call, checked against the payment rule
    /// with this many of its members signing.
    fn authorises(&self, name: &str, args: Vec<Val>, signing: u32) -> bool {
        let e = &self.e;
        let mut signers = Map::new(e);
        for member in self.members.iter().take(signing as usize) {
            signers.set(Signer::Delegated(member), Bytes::new(e));
        }
        let payload = AuthPayload {
            signers,
            context_rule_ids: vec![e, self.rule],
        };
        e.try_invoke_contract_check_auth::<SmartAccountError>(
            &self.account.address,
            &BytesN::from_array(e, &[7; 32]),
            payload.into_val(e),
            &vec![e, call(e, &self.token, name, args)],
        )
        .is_ok()
    }

    fn pays(&self, to: &Address, amount: i128, signing: u32) -> bool {
        let e = &self.e;
        let args = vec![
            e,
            self.account.address.to_val(),
            to.to_val(),
            amount.into_val(e),
        ];
        self.authorises("transfer", args, signing)
    }
}

/// The three policies hold together: a payment has to satisfy every one, and
/// one that any of them refuses uses up none of the limit.
#[test]
fn a_payment_has_to_pass_the_list_and_the_spending_limit() {
    let e = Env::default();
    let (payee, stranger) = (Address::generate(&e), Address::generate(&e));
    let t = Treasury::new(&[&payee], &e);

    // Within the limit, to a stranger: only the list refuses.
    assert!(!t.pays(&stranger, 600, 2));
    // To a listed payee, over the limit: only the limit refuses.
    assert!(!t.pays(&payee, 1_001, 2));
    // Both satisfied, and one signer short: only the threshold refuses.
    assert!(!t.pays(&payee, 600, 1));

    // Nothing above was counted, so this fits, and the next does not.
    assert!(t.pays(&payee, 600, 2));
    assert!(!t.pays(&payee, 401, 2));
    assert!(t.pays(&payee, 400, 2));
}

#[test]
fn the_account_refuses_an_allowance_through_the_payment_rule() {
    let e = Env::default();
    let payee = Address::generate(&e);
    let t = Treasury::new(&[&payee], &e);
    let args = vec![
        &e,
        t.account.address.to_val(),
        payee.to_val(),
        1i128.into_val(&e),
        1_000u32.into(),
    ];
    assert!(!t.authorises("approve", args, 2));
}

#[test]
fn a_treasury_changes_its_list_and_removing_the_rule_clears_it() {
    let e = Env::default();
    let (payee, newcomer) = (Address::generate(&e), Address::generate(&e));
    let t = Treasury::new(&[&payee], &e);
    let account = &t.account.address;

    assert!(!t.pays(&newcomer, 1, 2));
    t.payees.add_payee(&newcomer, &t.rule, account);
    assert!(t.pays(&newcomer, 1, 2));
    t.payees.remove_payee(&newcomer, &t.rule, account);
    assert!(!t.pays(&newcomer, 1, 2));

    // The account ignores a policy that fails to uninstall, so what matters is
    // that the list is gone, not that the rule is.
    t.account.remove_context_rule(&t.rule);
    refused(
        t.payees.try_get_payees(&t.rule, account),
        PayeePolicyError::NotInstalled,
    );
}

/// What a list costs, measured on the built WASM, for the module's
/// documentation. Not run by default, because it needs `make build-accounts`
/// first.
///
///   PAYEE_POLICY_WASM=target/wasm32v1-none/release/payee_policy.wasm \
///     cargo test --manifest-path contracts/accounts/Cargo.toml -p payee-policy \
///     -- --ignored --nocapture
///
/// A relative path is from `contracts/accounts/payee-policy`, where cargo runs
/// a package's tests.
#[test]
#[ignore]
fn report() {
    let path = std::env::var("PAYEE_POLICY_WASM").expect("PAYEE_POLICY_WASM names the built WASM");
    let wasm = std::fs::read(&path).expect("read the built WASM");
    std::println!("{} bytes of WASM", wasm.len());
    for n in [1, 20, 50, 100, MAX_PAYEES] {
        let e = Env::default();
        let id = e.register(wasm.as_slice(), ());
        let t = Alone::on(e, &id);
        let show = |what: &str| {
            let r = t.e.cost_estimate().resources();
            std::println!(
                "{n:>3} payees, {what}: {} instructions, {} bytes of memory, reads {} entries, \
                 writes {} ({} bytes), events {} bytes",
                r.instructions,
                r.mem_bytes,
                r.memory_read_entries + r.disk_read_entries,
                r.write_entries,
                r.write_bytes,
                r.contract_events_size_bytes,
            );
        };
        let payees = addresses(&t.e, n);
        t.install(&payees);
        show("install");
        // The last of the list and somebody not on it: the longest searches.
        assert!(t.enforce(&t.paying(payees.last_unchecked(), 1)).is_ok());
        show("enforce");
        t.policy
            .remove_payee(&payees.last_unchecked(), &1, &t.account);
        show("remove");
        t.policy.add_payee(&payees.last_unchecked(), &1, &t.account);
        show("add");
    }
}
