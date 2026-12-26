//! Each call the policy allows, and each way of bending one. The account is
//! stood in for by an address whose authorisation is mocked: what runs here is
//! the policy. `treasury-account` has the same payments made for real, through
//! the account's own check.

extern crate std;

use soroban_sdk::{
    auth::{Context, ContractContext},
    testutils::{Address as _, Ledger as _},
    vec, Address, Bytes, BytesN, Env, IntoVal, String, Symbol, Val, Vec,
};
use stellar_accounts::smart_account::{ContextRule, ContextRuleType, Signer};

use crate::{
    BridgePolicy, BridgePolicyAccountParams, BridgePolicyClient, BridgeRequest, Recipient,
    FORWARD_HOOK, MAX_LISTED,
};

const BASE: u32 = 6;
const RULE: u32 = 1;

struct Setup {
    env: Env,
    policy: Address,
    account: Address,
    token: Address,
    batcher: Address,
    bridge: Address,
    messenger: Address,
    payee: Address,
    friend: BytesN<32>,
    rule: ContextRule,
}

impl Setup {
    /// One of two members, up to 500 a day, to one payee here and one on Base.
    fn new() -> Self {
        let s = Self::uninstalled();
        s.client().install(&s.params(), &s.rule, &s.account);
        s
    }

    fn uninstalled() -> Self {
        let env = Env::default();
        env.ledger().set_sequence_number(100_000);
        env.mock_all_auths();
        let new = || Address::generate(&env);
        let (batcher, bridge, messenger) = (new(), new(), new());
        let route = (batcher.clone(), bridge.clone(), messenger.clone());
        let policy = env.register(BridgePolicy, route);
        let rule = ContextRule {
            id: RULE,
            context_type: ContextRuleType::Default,
            name: String::from_str(&env, "pay"),
            signers: vec![&env, Signer::Delegated(new()), Signer::Delegated(new())],
            signer_ids: vec![&env, 0, 1],
            policies: vec![&env, policy.clone()],
            policy_ids: vec![&env, 0],
            valid_until: None,
        };
        Setup {
            policy,
            account: new(),
            token: new(),
            batcher,
            bridge,
            messenger,
            payee: new(),
            friend: evm(&env, 0xaa),
            rule,
            env: env.clone(),
        }
    }

    fn client(&self) -> BridgePolicyClient<'_> {
        BridgePolicyClient::new(&self.env, &self.policy)
    }

    fn params(&self) -> BridgePolicyAccountParams {
        let e = &self.env;
        BridgePolicyAccountParams {
            limit: 500,
            payees: vec![e, self.payee.clone()],
            period_ledgers: 17_280,
            recipients: vec![
                e,
                Recipient {
                    address: self.friend.clone(),
                    domain: BASE,
                },
            ],
            threshold: 1,
            token: self.token.clone(),
        }
    }

    /// The code a call is refused with, or zero.
    fn ask(&self, contract: &Address, name: &str, args: Vec<Val>, signed: u32) -> u32 {
        let context = Context::Contract(ContractContext {
            contract: contract.clone(),
            fn_name: Symbol::new(&self.env, name),
            args,
        });
        let signers = self.rule.signers.slice(0..signed);
        match self
            .client()
            .try_enforce(&context, &signers, &self.rule, &self.account)
        {
            Ok(_) => 0,
            Err(Ok(error)) => error.get_code(),
            Err(Err(other)) => panic!("{other:?}"),
        }
    }

    /// Whether a call is refused for want of the account's authorisation.
    fn ask_errs(&self, contract: &Address, name: &str, args: Vec<Val>) -> bool {
        let context = Context::Contract(ContractContext {
            contract: contract.clone(),
            fn_name: Symbol::new(&self.env, name),
            args,
        });
        self.client()
            .try_enforce(&context, &self.rule.signers, &self.rule, &self.account)
            .is_err()
    }

    fn transfer(&self, to: &Address, amount: i128) -> u32 {
        let args = (self.account.clone(), to.clone(), amount).into_val(&self.env);
        self.ask(&self.token, "transfer", args, 1)
    }

    fn request(&self) -> BridgeRequest {
        BridgeRequest {
            user: self.account.clone(),
            amount: 100,
            destination_domain: BASE,
            mint_recipient: self.friend.clone(),
            max_fee: 5,
            min_finality_threshold: 2000,
            approval_expiration_ledger: 100_050,
            recipient_needs_account: false,
            recipient_owner: BytesN::from_array(&self.env, &[0; 32]),
            max_wrapper_fee: 5,
            deadline: 1,
        }
    }

    fn bridge(&self, change: impl FnOnce(&mut BridgeRequest)) -> u32 {
        let mut request = self.request();
        change(&mut request);
        self.ask(&self.bridge, "bridge", (request,).into_val(&self.env), 1)
    }

    fn burn(&self, change: impl FnOnce(&mut Burn)) -> u32 {
        let e = &self.env;
        let mut b = Burn {
            caller: self.account.clone(),
            amount: 100,
            domain: BASE,
            recipient: self.friend.clone(),
            token: self.token.clone(),
            finisher: BytesN::from_array(e, &[0; 32]),
            fee: 10,
            hook: Bytes::from_array(e, &FORWARD_HOOK),
        };
        change(&mut b);
        let args = (
            b.caller,
            b.amount,
            b.domain,
            b.recipient,
            b.token,
            b.finisher,
            b.fee,
            2000u32,
            b.hook,
        )
            .into_val(e);
        self.ask(&self.messenger, "deposit_for_burn_with_hook", args, 1)
    }
}

struct Burn {
    caller: Address,
    amount: i128,
    domain: u32,
    recipient: BytesN<32>,
    token: Address,
    finisher: BytesN<32>,
    fee: i128,
    hook: Bytes,
}

fn evm(e: &Env, byte: u8) -> BytesN<32> {
    let mut out = [byte; 32];
    out[..12].fill(0);
    BytesN::from_array(e, &out)
}

#[test]
fn both_kinds_of_payment_share_one_limit() {
    let s = Setup::new();
    assert_eq!(s.transfer(&s.payee, 200), 0);
    assert_eq!(s.burn(|b| b.amount = 250), 0);
    assert_eq!(s.transfer(&s.bridge, 10), 0);
    let spent = s.client().get_spending_limit_data(&RULE, &s.account);
    assert_eq!(spent.cached_total_spent, 460);

    assert_eq!(s.burn(|b| (b.amount, b.fee) = (41, 4)), 3221);
    assert_eq!(s.transfer(&s.payee, 41), 3221);
    assert_eq!(s.transfer(&s.payee, 40), 0);

    s.env.ledger().set_sequence_number(100_000 + 17_280);
    assert_eq!(s.burn(|b| b.amount = 500), 0, "the window has passed");
}

#[test]
fn only_listed_addresses_are_paid() {
    let s = Setup::new();
    let stranger = evm(&s.env, 0xbb);
    assert_eq!(s.transfer(&Address::generate(&s.env), 1), 4105);
    assert_eq!(s.transfer(&s.messenger, 1), 4105);
    assert_eq!(s.burn(|b| b.recipient = stranger.clone()), 4105);
    assert_eq!(s.burn(|b| b.domain = 26), 4105, "listed, on another chain");
    assert_eq!(s.bridge(|_| ()), 0);
    assert_eq!(s.bridge(|r| r.mint_recipient = stranger), 4105);
    assert_eq!(s.bridge(|r| r.destination_domain = 26), 4105);
}

#[test]
fn a_burn_that_would_lose_the_money_is_refused() {
    let s = Setup::new();
    let e = &s.env;
    let other = Address::generate(e);
    assert_eq!(
        s.burn(|b| b.finisher = evm(e, 1)),
        4104,
        "only they could finish it"
    );
    assert_eq!(
        s.burn(|b| b.hook = Bytes::new(e)),
        4104,
        "nobody would deliver it"
    );
    assert_eq!(s.burn(|b| b.fee = 11), 4104, "over a tenth goes to Circle");
    assert_eq!(s.burn(|b| b.fee = -1), 4104);
    assert_eq!(s.burn(|b| b.token = other.clone()), 4104);
    assert_eq!(s.burn(|b| b.caller = other.clone()), 4104);
    assert_eq!(s.burn(|b| (b.amount, b.fee) = (-100, 0)), 4104);
}

#[test]
fn nothing_else_passes() {
    let s = Setup::new();
    let e = &s.env;
    let me = &s.account;
    let other = Address::generate(e);

    let allow = |from: &Address, to: &Address| {
        let args = (from.clone(), to.clone(), 100i128, 100_050u32).into_val(e);
        s.ask(&s.token, "approve", args, 1)
    };
    assert_eq!(allow(me, &s.messenger), 0);
    assert_eq!(allow(me, &other), 4104);
    assert_eq!(allow(me, &s.bridge), 4104);
    assert_eq!(allow(me, &s.payee), 4104);
    assert_eq!(allow(&other, &s.messenger), 4104);

    assert_eq!(s.bridge(|r| r.user = other.clone()), 4104);
    assert_eq!(s.bridge(|r| r.recipient_needs_account = true), 4104);

    let from_other = (other.clone(), s.payee.clone(), 1i128).into_val(e);
    assert_eq!(s.ask(&s.token, "transfer", from_other, 1), 4104);
    assert_eq!(
        s.ask(&s.token, "burn", (me.clone(), 1i128).into_val(e), 1),
        4104
    );
    assert_eq!(s.ask(&s.token, "transfer", vec![e], 1), 4104);
    assert_eq!(s.ask(&s.bridge, "bridge", (7u32,).into_val(e), 1), 4104);
    assert_eq!(
        s.ask(me, "remove_context_rule", (RULE,).into_val(e), 1),
        4104
    );
    // The right call to the wrong contract.
    let transfer = (me.clone(), s.payee.clone(), 1i128).into_val(e);
    assert_eq!(s.ask(&other, "transfer", transfer, 1), 4104);
}

#[test]
fn a_batch_passes_and_what_is_in_it_is_still_checked() {
    let s = Setup::new();
    let e = &s.env;
    let batch = |contract: &Address, user: &Address| {
        let args = (user.clone(), vec![e, s.request(), s.request()]).into_val(e);
        s.ask(contract, "batch", args, 1)
    };
    assert_eq!(batch(&s.batcher, &s.account), 0);
    assert_eq!(batch(&s.batcher, &Address::generate(e)), 4104);
    assert_eq!(batch(&s.bridge, &s.account), 4104);
    assert_eq!(s.ask(&s.batcher, "batch", vec![e], 1), 4104);
    let bridge = (s.request(),).into_val(e);
    assert_eq!(s.ask(&s.batcher, "bridge", bridge, 1), 4104);
    assert_eq!(s.transfer(&s.batcher, 1), 4105, "it is never paid");

    // The calls under a batch are asked about one at a time.
    assert_eq!(s.burn(|b| b.amount = 300), 0);
    assert_eq!(s.burn(|b| b.amount = 201), 3221);
}

#[test]
fn it_counts_who_signed() {
    let s = Setup::uninstalled();
    let mut params = s.params();
    params.threshold = 2;
    s.client().install(&params, &s.rule, &s.account);
    let pay: Vec<Val> = (s.account.clone(), s.payee.clone(), 1i128).into_val(&s.env);
    assert_eq!(s.ask(&s.token, "transfer", pay.clone(), 0), 4106);
    assert_eq!(s.ask(&s.token, "transfer", pay.clone(), 1), 4106);
    assert_eq!(s.ask(&s.token, "transfer", pay, 2), 0);
}

#[test]
fn it_is_installed_only_as_it_can_be_relied_on() {
    let s = Setup::uninstalled();
    let e = &s.env;
    let refused = |rule: &ContextRule, change: &dyn Fn(&mut BridgePolicyAccountParams)| {
        let mut params = s.params();
        change(&mut params);
        match s.client().try_install(&params, rule, &s.account) {
            Err(Ok(error)) => error.get_code(),
            other => panic!("{other:?}"),
        }
    };
    let friend = s.params().recipients.get_unchecked(0);

    let mut narrow = s.rule.clone();
    narrow.context_type = ContextRuleType::CallContract(s.token.clone());
    assert_eq!(refused(&narrow, &|_| ()), 4103);
    let mut beside = s.rule.clone();
    beside.policies.push_back(Address::generate(e));
    assert_eq!(refused(&beside, &|_| ()), 4103);

    assert_eq!(refused(&s.rule, &|p| p.threshold = 0), 4107);
    assert_eq!(refused(&s.rule, &|p| p.threshold = 3), 4107);
    assert_eq!(
        refused(&s.rule, &|p| p.payees.push_back(s.payee.clone())),
        4107
    );
    assert_eq!(
        refused(&s.rule, &|p| p.recipients.push_back(friend.clone())),
        4107
    );
    assert_eq!(
        refused(&s.rule, &|p| p.recipients.push_back(Recipient {
            address: BytesN::from_array(e, &[0; 32]),
            domain: BASE,
        })),
        4107
    );
    assert_eq!(
        refused(&s.rule, &|p| (0..MAX_LISTED)
            .for_each(|_| p.payees.push_back(Address::generate(e)))),
        4107
    );
    assert_eq!(refused(&s.rule, &|p| p.limit = 0), 3222);

    assert_eq!(s.transfer(&s.payee, 1), 4101, "nothing was installed");
    s.client().install(&s.params(), &s.rule, &s.account);
    assert_eq!(refused(&s.rule, &|_| ()), 4102);
    s.client().uninstall(&s.rule, &s.account);
    assert_eq!(s.transfer(&s.payee, 1), 4101);
    s.client().install(&s.params(), &s.rule, &s.account);
}

#[test]
fn what_a_rule_allows_can_be_read() {
    let s = Setup::new();
    let reach = s.client().get_reach(&RULE, &s.account);
    assert_eq!(reach.payees, s.params().payees);
    assert_eq!(reach.recipients, s.params().recipients);
    assert_eq!((reach.threshold, reach.token), (1, s.token.clone()));
    let route = s.client().get_route();
    assert_eq!(
        (route.batcher, route.bridge, route.messenger),
        (s.batcher.clone(), s.bridge.clone(), s.messenger.clone())
    );
}

#[test]
fn only_the_account_can_use_or_change_its_rule() {
    let s = Setup::new();
    let e = &s.env;
    e.set_auths(&[]);
    let approve = (s.account.clone(), s.messenger.clone(), 1i128, 100_050u32).into_val(e);
    for refused in [
        s.client().try_uninstall(&s.rule, &s.account).is_err(),
        s.client()
            .try_install(&s.params(), &s.rule, &Address::generate(e))
            .is_err(),
        s.ask_errs(
            &s.token,
            "transfer",
            (s.account.clone(), s.payee.clone(), 1i128).into_val(e),
        ),
        s.ask_errs(&s.token, "approve", approve),
        s.ask_errs(&s.bridge, "bridge", (s.request(),).into_val(e)),
        s.ask_errs(
            &s.batcher,
            "batch",
            (s.account.clone(), vec![e, s.request()]).into_val(e),
        ),
    ] {
        assert!(refused);
    }
}
