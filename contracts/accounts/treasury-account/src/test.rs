//! A two-of-two treasury, signed for the way the network would see it: real
//! authorisation entries, not `mock_all_auths`, so that the account's own
//! `__check_auth`, its rule and its threshold policy all run.
//!
//! A member's wallet is stood in for by a contract account that approves what
//! it is asked to. A real member's wallet is an ordinary Stellar account that
//! signs the same entry with its key; what is under test here is whether the
//! treasury asks for it, not how the wallet answers.

extern crate std;

use bridge_policy::{BridgePolicy, BridgePolicyClient, BridgeRequest, Reach};
use payee_policy::{PayeePolicy, PayeePolicyClient};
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
    Address, Bytes, BytesN, Env, IntoVal, String, TryFromVal, Val, Vec,
};
use spending_policy::{SpendingPolicy, SpendingPolicyClient};
use stellar_accounts::{
    policies::spending_limit::{SpendingEntry, SpendingLimitData},
    smart_account::{
        AuthDigestPreimage, AuthPayload, ContextRule, ContextRuleType, Signer, SmartAccountError,
    },
};
use threshold_policy::{ThresholdPolicy, ThresholdPolicyClient};

use crate::{PayRule, Policies, Recipient, TreasuryAccount, TreasuryAccountClient};

const NOW: u32 = 100_000;
const EXPIRES: u32 = NOW + 100;
/// The rule the constructor writes for every call.
const MEMBERS_RULE: u32 = 0;
/// The first rule it writes for an asset.
const PAY_RULE: u32 = 1;
const DAY: u32 = 17_280;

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

/// Stands in for Circle's TokenMessengerMinter: takes what it is told to burn.
#[contract]
struct Messenger;

#[contractimpl]
impl Messenger {
    #[allow(clippy::too_many_arguments)]
    pub fn deposit_for_burn_with_hook(
        e: Env,
        caller: Address,
        amount: i128,
        _domain: u32,
        _recipient: BytesN<32>,
        token: Address,
        _finisher: BytesN<32>,
        _max_fee: i128,
        _finality: u32,
        _hook: Bytes,
    ) {
        caller.require_auth();
        let me = e.current_contract_address();
        token::TokenClient::new(&e, &token).transfer_from(&me, &caller, &me, &amount);
    }
}

/// Stands in for XebraCctpWrapper v2: its calls, in its order, with a fee of 3.
/// The real one is what `e2e/crosschain_test.go` pays through.
#[contract]
struct Bridge;

#[contractimpl]
impl Bridge {
    pub fn __constructor(e: Env, token: Address, messenger: Address) {
        e.storage().instance().set(&0, &(token, messenger));
    }

    pub fn bridge(e: Env, req: BridgeRequest) {
        req.user.require_auth();
        let (token, messenger): (Address, Address) = e.storage().instance().get(&0).unwrap();
        let coin = token::TokenClient::new(&e, &token);
        let net = req.amount - 3;
        coin.transfer(&req.user, e.current_contract_address(), &3);
        coin.approve(&req.user, &messenger, &net, &req.approval_expiration_ledger);
        MessengerClient::new(&e, &messenger).deposit_for_burn_with_hook(
            &req.user,
            &net,
            &req.destination_domain,
            &req.mint_recipient,
            &token,
            &BytesN::from_array(&e, &[0; 32]),
            &req.max_fee,
            &req.min_finality_threshold,
            &forward_hook(&e),
        );
    }
}

/// Stands in for XebraBatchRouter: one signature over all of them, then the
/// bridge once for each.
#[contract]
struct Batcher;

#[contractimpl]
impl Batcher {
    pub fn __constructor(e: Env, bridge: Address) {
        e.storage().instance().set(&0, &bridge);
    }

    pub fn batch(e: Env, user: Address, reqs: Vec<BridgeRequest>) {
        user.require_auth();
        let bridge: Address = e.storage().instance().get(&0).unwrap();
        for req in reqs.iter() {
            BridgeClient::new(&e, &bridge).bridge(&req);
        }
    }
}

fn forward_hook(e: &Env) -> Bytes {
    let mut hook = [0; 32];
    hook[..12].copy_from_slice(b"cctp-forward");
    Bytes::from_array(e, &hook)
}

/// A network past its first day, as every real one is. Before that,
/// `spending_limit` forgets a payment within the ledger it was made in.
fn network() -> Env {
    let env = Env::default();
    env.ledger().set_sequence_number(NOW);
    env
}

struct Treasury {
    env: Env,
    account: Address,
    members: std::vec::Vec<Address>,
    policy: Address,
    policies: Policies,
    batcher: Address,
    bridge: Address,
    token: Address,
    /// Nothing may be authorised twice under one nonce.
    nonce: std::cell::Cell<i64>,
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

fn calls(of: &SorobanAuthorizedInvocation) -> u32 {
    1 + of.sub_invocations.iter().map(calls).sum::<u32>()
}

/// What the account's entry commits to, as the network computes it.
fn signature_payload(e: &Env, nonce: i64, invocation: &SorobanAuthorizedInvocation) -> BytesN<32> {
    let preimage = HashIdPreimage::SorobanAuthorization(HashIdPreimageSorobanAuthorization {
        network_id: XdrHash(e.ledger().get().network_id),
        nonce,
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
        let env = network();
        let policy = env.register(ThresholdPolicy, ());
        Self::on(env, policy, members, threshold)
    }

    /// The same, on a threshold policy that is already deployed.
    fn on(env: Env, policy: Address, members: usize, threshold: u32) -> Self {
        Self::with(env, policy, members, threshold, |_, _| std::vec![])
    }

    /// Two of three for anything, and one of them alone for up to 500 a day to
    /// `payees`.
    fn guarded(env: Env, payees: Option<Vec<Address>>) -> Self {
        let policy = env.register(ThresholdPolicy, ());
        Self::with(env, policy, 3, 2, |_, token| {
            std::vec![PayRule {
                asset: token.clone(),
                limit: 500,
                payees,
                period_ledgers: DAY,
                recipients: Vec::new(token.env()),
                threshold: 1,
            }]
        })
    }

    fn with(
        env: Env,
        policy: Address,
        members: usize,
        threshold: u32,
        rules: impl FnOnce(&Env, &Address) -> std::vec::Vec<PayRule>,
    ) -> Self {
        let members: std::vec::Vec<Address> =
            (0..members).map(|_| env.register(Wallet, ())).collect();
        let token = env
            .register_stellar_asset_contract_v2(Address::generate(&env))
            .address();
        let messenger = env.register(Messenger, ());
        let bridge = env.register(Bridge, (token.clone(), messenger.clone()));
        let batcher = env.register(Batcher, (bridge.clone(),));
        let policies = Policies {
            bridge: env.register(BridgePolicy, (batcher.clone(), bridge.clone(), messenger)),
            payees: env.register(PayeePolicy, ()),
            spending: env.register(SpendingPolicy, ()),
            threshold: policy.clone(),
        };
        let account = env.register(
            TreasuryAccount,
            (
                Vec::from_slice(&env, &members),
                threshold,
                policies.clone(),
                Vec::from_slice(&env, &rules(&env, &token)),
            ),
        );
        // Minting needs the issuer's authorisation, and only this once.
        env.mock_all_auths();
        token::StellarAssetClient::new(&env, &token).mint(&account, &1_000);
        env.set_auths(&[]);
        Treasury {
            env,
            account,
            members,
            policy,
            policies,
            batcher,
            bridge,
            token,
            nonce: std::cell::Cell::new(0),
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
        self.authorise_under(MEMBERS_RULE, invocation, listed, approving)
    }

    /// The same, naming the rule to be checked against.
    fn authorise_under(
        &self,
        rule: u32,
        invocation: SorobanAuthorizedInvocation,
        listed: &[&Address],
        approving: &[&Address],
    ) {
        let e = &self.env;
        // One for each call the account authorises, those under the first
        // included.
        let rules = Vec::from_iter(e, (0..calls(&invocation)).map(|_| rule));
        let nonce = self.nonce.get() + 1;
        self.nonce.set(nonce);
        let mut signers = map![e];
        for member in listed {
            signers.set(Signer::Delegated((*member).clone()), Bytes::new(e));
        }
        let payload = AuthPayload {
            signers,
            context_rule_ids: rules.clone(),
        };
        let preimage = AuthDigestPreimage {
            account: self.account.clone(),
            signature_payload: signature_payload(e, nonce, &invocation),
            context_rule_ids: rules.clone(),
        };

        let mut entries = std::vec![entry(
            &self.account,
            nonce,
            to_scval(e, payload),
            invocation
        )];
        for wallet in approving {
            entries.push(entry(
                wallet,
                nonce,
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

    /// Tries to send `amount` through the bridge under the pay rule, on one
    /// member's approval.
    fn send_abroad(&self, domain: u32, to: &BytesN<32>, amount: i128) -> bool {
        let (request, root) = self.abroad(domain, to, amount);
        let one = &self.members[0];
        self.authorise_under(PAY_RULE, root, &[one], &[one]);
        BridgeClient::new(&self.env, &self.bridge)
            .try_bridge(&request)
            .is_ok()
    }

    /// The same for several payments at once, through the batcher.
    fn send_all_abroad(&self, payments: &[(u32, &BytesN<32>, i128)]) -> bool {
        let e = &self.env;
        let made = payments.iter().map(|(d, to, n)| self.abroad(*d, to, *n));
        let (requests, calls): (std::vec::Vec<_>, std::vec::Vec<_>) = made.unzip();
        let requests = Vec::from_slice(e, &requests);
        let mut root = call(
            &self.batcher,
            "batch",
            std::vec![
                to_scval(e, self.account.clone()),
                to_scval(e, requests.clone())
            ],
        );
        root.sub_invocations = calls.try_into().unwrap();
        let one = &self.members[0];
        self.authorise_under(PAY_RULE, root, &[one], &[one]);
        BatcherClient::new(e, &self.batcher)
            .try_batch(&self.account, &requests)
            .is_ok()
    }

    /// A payment through the bridge, and what the account authorises for it.
    fn abroad(
        &self,
        domain: u32,
        to: &BytesN<32>,
        amount: i128,
    ) -> (BridgeRequest, SorobanAuthorizedInvocation) {
        let e = &self.env;
        let (me, net) = (&self.account, amount - 3);
        let none = BytesN::from_array(e, &[0; 32]);
        let messenger = BridgePolicyClient::new(e, &self.policies.bridge)
            .get_route()
            .messenger;
        let request = BridgeRequest {
            user: me.clone(),
            amount,
            destination_domain: domain,
            mint_recipient: to.clone(),
            max_fee: 1,
            min_finality_threshold: 2000,
            approval_expiration_ledger: NOW + 50,
            recipient_needs_account: false,
            recipient_owner: none.clone(),
            max_wrapper_fee: 3,
            deadline: 1,
        };
        let v = |x: Val| ScVal::try_from_val(e, &x).unwrap();
        let mut root = call(
            &self.bridge,
            "bridge",
            std::vec![to_scval(e, request.clone())],
        );
        root.sub_invocations = std::vec![
            call(
                &self.token,
                "transfer",
                std::vec![
                    to_scval(e, me.clone()),
                    to_scval(e, self.bridge.clone()),
                    v(3i128.into_val(e))
                ],
            ),
            call(
                &self.token,
                "approve",
                std::vec![
                    to_scval(e, me.clone()),
                    to_scval(e, messenger.clone()),
                    to_scval(e, net),
                    to_scval(e, NOW + 50)
                ],
            ),
            call(
                &messenger,
                "deposit_for_burn_with_hook",
                std::vec![
                    to_scval(e, me.clone()),
                    to_scval(e, net),
                    to_scval(e, domain),
                    to_scval(e, to.clone()),
                    to_scval(e, self.token.clone()),
                    to_scval(e, none),
                    to_scval(e, 1i128),
                    to_scval(e, 2000u32),
                    to_scval(e, forward_hook(e))
                ],
            ),
        ]
        .try_into()
        .unwrap();
        (request, root)
    }

    /// Tries to move `amount` of the token out of the treasury to `to`, with
    /// the given members listed and approving.
    fn pay(&self, to: &Address, amount: i128, listed: &[&Address], approving: &[&Address]) -> bool {
        self.pay_under(MEMBERS_RULE, to, amount, listed, approving)
    }

    fn pay_under(
        &self,
        rule: u32,
        to: &Address,
        amount: i128,
        listed: &[&Address],
        approving: &[&Address],
    ) -> bool {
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
        self.authorise_under(rule, invocation, listed, approving);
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
    assert_eq!(rule.context_type, ContextRuleType::Default);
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
    let env = network();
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

#[test]
fn the_constructor_writes_a_rule_for_each_asset() {
    let env = network();
    let payees = vec![&env, Address::generate(&env)];
    let t = Treasury::guarded(env, Some(payees.clone()));
    let client = t.client();
    assert_eq!(client.get_context_rules_count(), 2);
    let rule = client.get_context_rule(&PAY_RULE);
    assert_eq!(
        rule.context_type,
        ContextRuleType::CallContract(t.token.clone())
    );
    assert_eq!(rule.valid_until, None);
    assert_eq!(rule.signers.len(), 3);
    assert_eq!(rule.policies.len(), 3);

    let e = &t.env;
    let thresholds = ThresholdPolicyClient::new(e, &t.policies.threshold);
    assert_eq!(thresholds.get_threshold(&MEMBERS_RULE, &t.account), 2);
    assert_eq!(thresholds.get_threshold(&PAY_RULE, &t.account), 1);
    let limit = SpendingPolicyClient::new(e, &t.policies.spending)
        .get_spending_limit_data(&PAY_RULE, &t.account);
    assert_eq!((limit.spending_limit, limit.period_ledgers), (500, DAY));
    assert_eq!(
        PayeePolicyClient::new(e, &t.policies.payees).get_payees(&PAY_RULE, &t.account),
        payees
    );
}

#[test]
fn a_listed_payee_is_paid_by_one_member() {
    let env = network();
    let payee = Address::generate(&env);
    let t = Treasury::guarded(env.clone(), Some(vec![&env, payee.clone()]));
    let one = &t.members[0];

    assert!(t.pay_under(PAY_RULE, &payee, 300, &[one], &[one]));
    assert_eq!(t.balance(&payee), 300);
}

#[test]
fn one_member_cannot_pay_anybody_else() {
    let env = network();
    let payee = Address::generate(&env);
    let stranger = Address::generate(&env);
    let t = Treasury::guarded(env.clone(), Some(vec![&env, payee]));
    let (a, b) = (&t.members[0], &t.members[1]);

    assert!(!t.pay_under(PAY_RULE, &stranger, 1, &[a], &[a]));
    // Naming the other rule does not help: that one asks for two.
    assert!(!t.pay(&stranger, 1, &[a], &[a]));
    // Two members under the narrow rule are still held to the list.
    assert!(!t.pay_under(PAY_RULE, &stranger, 1, &[a, b], &[a, b]));
    assert_eq!(t.balance(&stranger), 0);

    assert!(t.pay(&stranger, 1, &[a, b], &[a, b]));
    assert_eq!(t.balance(&stranger), 1);
}

#[test]
fn one_member_is_held_to_the_limit_over_the_window() {
    let env = network();
    let payee = Address::generate(&env);
    let t = Treasury::guarded(env.clone(), Some(vec![&env, payee.clone()]));
    let (a, b) = (&t.members[0], &t.members[1]);

    assert!(!t.pay_under(PAY_RULE, &payee, 501, &[a], &[a]));
    assert!(t.pay_under(PAY_RULE, &payee, 300, &[a], &[a]));
    // The limit is the treasury's and not each member's.
    assert!(!t.pay_under(PAY_RULE, &payee, 201, &[b], &[b]));
    assert!(t.pay_under(PAY_RULE, &payee, 200, &[b], &[b]));
    assert!(!t.pay_under(PAY_RULE, &payee, 1, &[a], &[a]));
    assert_eq!(t.balance(&payee), 500);

    // Past it, two members can still pay.
    assert!(t.pay(&payee, 100, &[a, b], &[a, b]));
    assert_eq!(t.balance(&payee), 600);
}

#[test]
fn nobody_who_is_not_a_member_can_pay() {
    let env = network();
    let payee = Address::generate(&env);
    let t = Treasury::guarded(env.clone(), Some(vec![&env, payee.clone()]));
    let server = env.register(Wallet, ());

    // Whoever relays the transaction is in this position.
    assert!(!t.pay_under(PAY_RULE, &payee, 1, &[&server], &[&server]));
    assert!(!t.pay_under(PAY_RULE, &payee, 1, &[], &[]));
    assert_eq!(t.balance(&payee), 0);
}

#[test]
fn one_member_cannot_loosen_the_rules() {
    let env = network();
    let payee = Address::generate(&env);
    let t = Treasury::guarded(env.clone(), Some(vec![&env, payee]));
    let (a, b) = (&t.members[0], &t.members[1]);
    let e = &t.env;
    let stranger = Address::generate(e);
    let list = PayeePolicyClient::new(e, &t.policies.payees);
    let add = || {
        call(
            &t.policies.payees,
            "add_payee",
            std::vec![
                to_scval(e, stranger.clone()),
                to_scval(e, PAY_RULE),
                to_scval(e, t.account.clone())
            ],
        )
    };

    for rule in [MEMBERS_RULE, PAY_RULE] {
        t.authorise_under(rule, add(), &[a], &[a]);
        assert!(list
            .try_add_payee(&stranger, &PAY_RULE, &t.account)
            .is_err());
    }
    assert_eq!(list.get_payees(&PAY_RULE, &t.account).len(), 1);

    t.authorise(add(), &[a, b], &[a, b]);
    list.add_payee(&stranger, &PAY_RULE, &t.account);
    assert_eq!(list.get_payees(&PAY_RULE, &t.account).len(), 2);
}

#[test]
fn no_list_is_anybody_and_an_empty_one_is_nobody() {
    let env = network();
    let anybody = Address::generate(&env);

    let open = Treasury::guarded(env.clone(), None);
    let one = &open.members[0];
    assert!(open.pay_under(PAY_RULE, &anybody, 1, &[one], &[one]));

    let shut = Treasury::guarded(env.clone(), Some(Vec::new(&env)));
    let one = &shut.members[0];
    assert!(!shut.pay_under(PAY_RULE, &anybody, 1, &[one], &[one]));
}

/// A treasury whose members may each pay `payee` here and `friend` on Base.
fn abroad(payee: &Address, friend: &BytesN<32>, env: Env) -> Treasury {
    let policy = env.register(ThresholdPolicy, ());
    Treasury::with(env, policy, 3, 2, |e, token| {
        std::vec![PayRule {
            asset: token.clone(),
            limit: 500,
            payees: Some(vec![e, payee.clone()]),
            period_ledgers: DAY,
            recipients: vec![
                e,
                Recipient {
                    address: friend.clone(),
                    domain: 6,
                },
            ],
            threshold: 1,
        }]
    })
}

#[test]
fn a_listed_recipient_on_another_chain_is_paid_by_one_member() {
    let env = network();
    let payee = Address::generate(&env);
    let friend = BytesN::from_array(&env, &[7; 32]);
    let stranger = BytesN::from_array(&env, &[8; 32]);
    let t = abroad(&payee, &friend, env);
    let one = &t.members[0];

    assert!(t.send_abroad(6, &friend, 300));
    assert_eq!(t.balance(&t.account), 700);
    assert_eq!(t.balance(&t.bridge), 3);

    assert!(!t.send_abroad(6, &stranger, 10), "not on the list");
    assert!(!t.send_abroad(26, &friend, 10), "listed on another chain");
    assert!(!t.send_abroad(6, &friend, 201), "over what is left");
    assert!(!t.pay_under(PAY_RULE, &payee, 201, &[one], &[one]));
    assert!(t.pay_under(PAY_RULE, &payee, 200, &[one], &[one]));
    assert_eq!(t.balance(&t.account), 500);
    assert_eq!(t.balance(&payee), 200);
}

#[test]
fn a_batch_to_other_chains_is_paid_whole_or_not_at_all() {
    let env = network();
    let payee = Address::generate(&env);
    let friend = BytesN::from_array(&env, &[7; 32]);
    let stranger = BytesN::from_array(&env, &[8; 32]);
    let t = abroad(&payee, &friend, env);

    assert!(!t.send_all_abroad(&[(6, &friend, 100), (6, &stranger, 10)]));
    assert!(!t.send_all_abroad(&[(6, &friend, 100), (26, &friend, 10)]));
    assert!(
        !t.send_all_abroad(&[(6, &friend, 300), (6, &friend, 201)]),
        "each is within the limit, and the two are not"
    );
    assert_eq!(t.balance(&t.account), 1_000);

    assert!(t.send_all_abroad(&[(6, &friend, 300), (6, &friend, 150)]));
    assert_eq!(t.balance(&t.account), 550);
    assert_eq!(t.balance(&t.bridge), 6);
    assert!(
        !t.send_abroad(6, &friend, 51),
        "what was refused counted for nothing, and this did"
    );
    assert!(t.send_abroad(6, &friend, 50));
}

/// The rule matches every call, so what keeps one member from rewriting the
/// treasury with it is the policy, and what keeps them from it when the policy
/// is gone is that a rule with none needs all of its signers.
#[test]
fn the_rule_for_other_chains_is_not_a_way_in() {
    let env = network();
    let payee = Address::generate(&env);
    let friend = BytesN::from_array(&env, &[7; 32]);
    let t = abroad(&payee, &friend, env);
    let e = &t.env;
    let [a, b, _] = &t.members[..] else {
        unreachable!()
    };
    let remove = |under: u32, rule: u32, by: &[&Address]| {
        let policy = t
            .client()
            .get_context_rule(&rule)
            .policy_ids
            .get_unchecked(0);
        let ask = call(
            &t.account,
            "remove_policy",
            std::vec![to_scval(e, rule), to_scval(e, policy)],
        );
        t.authorise_under(under, ask, by, by);
        t.client().try_remove_policy(&rule, &policy).is_ok()
    };

    assert!(!remove(PAY_RULE, MEMBERS_RULE, &[a]));
    assert!(!remove(PAY_RULE, PAY_RULE, &[a]));
    assert!(!t.pay_under(PAY_RULE, &Address::generate(e), 1, &[a], &[a]));

    assert!(remove(MEMBERS_RULE, PAY_RULE, &[a, b]));
    assert!(!t.pay_under(PAY_RULE, &payee, 1, &[a], &[a]));
    assert!(!t.pay_under(PAY_RULE, &payee, 1, &[a, b], &[a, b]));
}

/// The values stelfin's Go code sends and reads, as this contract's own types
/// encode them. `contracts/smartaccount/abi_test.go` checks Go against the file.
///
/// After a deliberate change: `UPDATE_GOLDEN=1 cargo test -p treasury-account`.
#[test]
fn the_encoding_is_the_one_stelfin_uses() {
    let env = network();
    let a = |text: &str| Address::from_str(&env, text);
    let ada = a("GDKQYYPKNOHKK6W5JVT57WZDEWHQY5IQYLZHFNXS2326H7ROC5ZU5763");
    let ben = a("GDKPHLEWQQIGMPZDRXDPMFU7YMG6QVFJK7L2XGKXW5X56HED3GBUOFMW");
    let policies = Policies {
        bridge: a("CBKBCGWRTE2LGLSJZV33GVAX5GI3ESSZLUCIZL2UTPCTWFIERJIXIFFG"),
        payees: a("CDHON2V7V53KHIIRMGOUJ3RA5W7QHICUNALT33VF6GNCQCPA26L2V4ZF"),
        spending: a("CA5KDGHNBGWEKZ5YOSJEORZMPHHJRCSO3QZCENIU4OATF6LFUSFDJQ74"),
        threshold: a("CAYOUQNX5CTYZA32SF26EMH5SBPE4YMQ4WQMQTZAKSQS6Y5OBJAXRTIM"),
    };
    let asset = a("CDLZFC3SYJYDZT7K67VZ75HPJVIEUVNIXF47ZG2FB2RMQQVU2HHGCYSC");
    let open = PayRule {
        asset: asset.clone(),
        limit: 5_000_000_000,
        payees: None,
        period_ledgers: DAY,
        recipients: vec![&env],
        threshold: 1,
    };
    let listed = PayRule {
        payees: Some(vec![&env, ben.clone()]),
        ..open.clone()
    };
    let abroad = Recipient {
        address: BytesN::from_array(&env, &[7; 32]),
        domain: 6,
    };
    let beyond = PayRule {
        recipients: vec![&env, abroad.clone()],
        ..listed.clone()
    };
    let reach = Reach {
        payees: vec![&env, ben.clone()],
        recipients: vec![
            &env,
            bridge_policy::Recipient {
                address: abroad.address,
                domain: abroad.domain,
            },
        ],
        threshold: 1,
        token: asset.clone(),
    };
    let rule = ContextRule {
        id: PAY_RULE,
        context_type: ContextRuleType::CallContract(asset),
        name: String::from_str(&env, "pay"),
        signers: vec![&env, Signer::Delegated(ada), Signer::Delegated(ben)],
        signer_ids: vec![&env, 0, 1],
        policies: vec![&env, policies.threshold.clone(), policies.spending.clone()],
        policy_ids: vec![&env, 0, 1],
        valid_until: None,
    };
    let everything = ContextRule {
        id: MEMBERS_RULE,
        context_type: ContextRuleType::Default,
        valid_until: Some(NOW),
        ..rule.clone()
    };
    let spent = SpendingLimitData {
        spending_limit: 5_000_000_000,
        period_ledgers: DAY,
        spending_history: vec![
            &env,
            SpendingEntry {
                amount: 10,
                ledger_sequence: NOW - DAY,
            },
            SpendingEntry {
                amount: 7,
                ledger_sequence: NOW,
            },
        ],
        cached_total_spent: 17,
    };

    let route = bridge_policy::Route {
        batcher: a("CC7ZLBD534WFN7RZRWAAIA6SR5JYX26IANGWQIEPITCTRJPB3P3FYIS5"),
        bridge: a("CBKBCGWRTE2LGLSJZV33GVAX5GI3ESSZLUCIZL2UTPCTWFIERJIXIFFG"),
        messenger: a("CDNG7HXAPBWICI2E3AUBP3YZWZELJLYSB6F5CC7WLDTLTHVM74SLRTHP"),
    };

    let values = [
        ("policies", to_scval(&env, policies)),
        ("rule_open", to_scval(&env, open)),
        ("rule_listed", to_scval(&env, listed)),
        ("rule_beyond", to_scval(&env, beyond)),
        ("reach", to_scval(&env, reach)),
        ("route", to_scval(&env, route)),
        ("context_rule", to_scval(&env, rule)),
        ("context_rule_default", to_scval(&env, everything)),
        ("spending_limit_data", to_scval(&env, spent)),
    ];
    let mut ours = std::string::String::new();
    for (name, value) in values {
        ours.push_str(name);
        ours.push('\t');
        for byte in value.to_xdr(Limits::none()).unwrap() {
            ours.push_str(&std::format!("{byte:02x}"));
        }
        ours.push('\n');
    }
    let path = std::path::Path::new(env!("CARGO_MANIFEST_DIR")).join("testdata/abi.tsv");
    if std::env::var("UPDATE_GOLDEN").is_ok() {
        std::fs::create_dir_all(path.parent().unwrap()).unwrap();
        std::fs::write(&path, &ours).expect("write the golden file");
    }
    let golden = std::fs::read_to_string(&path).expect("read the golden file");
    assert_eq!(ours, golden, "the encoding has changed: see this test");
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
        let env = network();
        let wallets: std::vec::Vec<Address> =
            (0..members).map(|_| env.register(Wallet, ())).collect();
        let nowhere = Address::generate(&env);
        let policies = Policies {
            bridge: env.register(BridgePolicy, (nowhere.clone(), nowhere.clone(), nowhere)),
            payees: env.register(PayeePolicy, ()),
            spending: env.register(SpendingPolicy, ()),
            threshold: env.register(ThresholdPolicy, ()),
        };
        env.register(
            TreasuryAccount,
            (
                Vec::from_slice(&env, &wallets),
                2u32,
                policies,
                Vec::<PayRule>::new(&env),
            ),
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
