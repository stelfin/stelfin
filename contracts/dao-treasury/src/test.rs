#![cfg(test)]

//! Tests for the treasury.
//!
//! A note on `mock_all_auths`, because it is the difference between a suite
//! that proves something and one that proves nothing.
//!
//! `mock_all_auths` makes every `require_auth` succeed. Under it, a contract
//! that had no authorisation checks at all would pass every test in this file
//! except the ones that assert a specific caller. So the checks that matter —
//! only a member may propose or vote, only its proposer may withdraw a
//! proposal, and `execute` deliberately needs nobody — are asserted with
//! `mock_auths`, which grants exactly one signature and nothing else, or with
//! no mocking at all.
//!
//! It is used the other way round as well, and that is the more important use
//! in this version. The claim this contract makes is that no single key can
//! move the treasury's money or change its rules. The tests for that claim run
//! with every signature granted — every `require_auth` passing, for anybody —
//! and show that it still cannot be done. A claim about what a key cannot do
//! is only tested by handing over all the keys.

extern crate std;

use soroban_sdk::testutils::storage::{Instance as _, Persistent as _};
use soroban_sdk::testutils::{Address as _, Events as _, Ledger};
use soroban_sdk::{testutils::MockAuth, testutils::MockAuthInvoke};
use soroban_sdk::{token, vec, Address, BytesN, Env, IntoVal, Vec};

use crate::policy::KEEP_LEDGERS;
use crate::types::{Action, Error, Member, Payment, Policy, Status};
use crate::{DaoTreasury, DaoTreasuryClient, Key};

const DAY: u64 = 86_400;
const START: u64 = 1_700_000_000;

/// A policy that passes a proposal when more than half of a quorum agrees, with
/// a day of voting and a day of timelock, and no auto-spend.
fn strict() -> Policy {
    Policy {
        quorum_bps: 5_000,
        approval_bps: 6_000,
        voting_period: DAY,
        timelock: DAY,
        spend_limit: 0,
        spend_window: 0,
    }
}

struct Fixture<'a> {
    env: Env,
    client: DaoTreasuryClient<'a>,
    contract: Address,
    token: Address,
    ada: Address,
    bo: Address,
    cy: Address,
    payee: Address,
}

fn member(address: &Address, weight: u32) -> Member {
    Member {
        address: address.clone(),
        weight,
    }
}

/// Three members of equal weight, one recipient they may pay, and a million of
/// a token in the treasury.
fn setup(policy: Policy) -> Fixture<'static> {
    let env = Env::default();
    env.ledger().set_timestamp(START);

    let ada = Address::generate(&env);
    let bo = Address::generate(&env);
    let cy = Address::generate(&env);
    let payee = Address::generate(&env);

    let contract = env.register(
        DaoTreasury,
        (
            policy,
            vec![&env, member(&ada, 1), member(&bo, 1), member(&cy, 1)],
            vec![&env, payee.clone()],
        ),
    );
    let client = DaoTreasuryClient::new(&env, &contract);

    let issuer = Address::generate(&env);
    let asset = env.register_stellar_asset_contract_v2(issuer);
    let token = asset.address();
    env.mock_all_auths();
    token::StellarAssetClient::new(&env, &token).mint(&contract, &1_000_000);
    // Nothing is left granted. Each test says what it grants.
    env.set_auths(&[]);

    Fixture {
        env,
        client,
        contract,
        token,
        ada,
        bo,
        cy,
        payee,
    }
}

fn memo(env: &Env) -> BytesN<32> {
    BytesN::from_array(env, &[7u8; 32])
}

impl Fixture<'_> {
    fn pay(&self, amount: i128) -> Action {
        Action::Pay(Payment {
            token: self.token.clone(),
            to: self.payee.clone(),
            amount,
        })
    }

    fn balance(&self, of: &Address) -> i128 {
        token::Client::new(&self.env, &self.token).balance(of)
    }

    fn at(&self, seconds_after_start: u64) {
        self.env.ledger().set_timestamp(START + seconds_after_start);
    }

    /// Opens a proposal and has Ada and Bo vote for it: two of three, which
    /// under `strict` settles it at once.
    fn passed(&self, action: &Action) -> u32 {
        self.env.mock_all_auths();
        let id = self.client.propose(&self.ada, action, &memo(&self.env));
        self.client.vote(&self.ada, &id, &true);
        self.client.vote(&self.bo, &id, &true);
        id
    }
}

fn refused<T: core::fmt::Debug, E: core::fmt::Debug>(
    result: Result<Result<T, E>, Result<Error, soroban_sdk::InvokeError>>,
) -> Error {
    result
        .expect_err("was not refused")
        .expect("refused, but not by the contract")
}

// ---------------------------------------------------------------------------
// How a treasury starts
// ---------------------------------------------------------------------------

#[test]
fn a_treasury_starts_with_its_rules_its_members_and_whom_it_may_pay() {
    let f = setup(strict());

    assert_eq!(f.client.version(), 2);
    assert_eq!(f.client.policy(), strict());
    assert_eq!(
        f.client.members(),
        vec![&f.env, f.ada.clone(), f.bo.clone(), f.cy.clone()]
    );
    assert_eq!(f.client.total_weight(), 3);
    assert_eq!(f.client.member_weight(&f.bo), 1);
    assert_eq!(f.client.member_weight(&f.payee), 0);
    assert_eq!(f.client.allowlist(), vec![&f.env, f.payee.clone()]);
    assert_eq!(f.client.proposal_count(), 0);
}

/// Creating one fails outright rather than leaving something half set up.
fn creation_fails(policy: Policy, build: fn(&Env) -> Vec<Member>) -> bool {
    std::panic::catch_unwind(|| {
        let env = Env::default();
        let members = build(&env);
        env.register(DaoTreasury, (policy, members, Vec::<Address>::new(&env)));
    })
    .is_err()
}

fn three(env: &Env) -> Vec<Member> {
    vec![
        env,
        member(&Address::generate(env), 1),
        member(&Address::generate(env), 1),
        member(&Address::generate(env), 1),
    ]
}

#[test]
fn a_treasury_that_could_not_work_cannot_be_created() {
    let policies = [
        // A treasury that can never reach quorum again, discovered at the worst
        // possible moment.
        Policy {
            quorum_bps: 0,
            ..strict()
        },
        Policy {
            quorum_bps: 10_001,
            ..strict()
        },
        // At exactly half, a tie passes. Nobody describes their treasury that
        // way.
        Policy {
            approval_bps: 5_000,
            ..strict()
        },
        Policy {
            approval_bps: 4_000,
            ..strict()
        },
        Policy {
            approval_bps: 10_001,
            ..strict()
        },
        // Voting that is open for no time at all.
        Policy {
            voting_period: 0,
            ..strict()
        },
        Policy {
            spend_limit: -1,
            ..strict()
        },
        // A limit with no window never resets.
        Policy {
            spend_limit: 100,
            spend_window: 0,
            ..strict()
        },
        // Periods so long that adding one to the time would overflow, and
        // every proposal after it would fail — the one to put it right too.
        Policy {
            voting_period: u64::MAX,
            ..strict()
        },
        Policy {
            timelock: u64::MAX,
            ..strict()
        },
        Policy {
            spend_limit: 100,
            spend_window: u64::MAX,
            ..strict()
        },
        Policy {
            voting_period: 366 * DAY,
            ..strict()
        },
    ];
    for policy in policies {
        assert!(
            creation_fails(policy.clone(), three),
            "created with {policy:?}"
        );
    }

    // And the members have to be members.
    assert!(
        creation_fails(strict(), Vec::new),
        "created with nobody in it"
    );
    assert!(
        creation_fails(strict(), |env| vec![
            env,
            member(&Address::generate(env), 0)
        ]),
        "created with a member who has no say"
    );
    assert!(
        creation_fails(strict(), |env| {
            let twice = Address::generate(env);
            vec![env, member(&twice, 1), member(&twice, 2)]
        }),
        "created with one member listed twice"
    );

    // The premise: the same code does create one when it is given something
    // that can work.
    assert!(!creation_fails(strict(), three));
}

// ---------------------------------------------------------------------------
// Nobody stands above the members
// ---------------------------------------------------------------------------

/// The claim this version exists to make, tested by handing over every key.
///
/// Every `require_auth` passes here, for anybody. One member, with all of that,
/// tries each thing that would give them the treasury: a payment to themselves,
/// the policy, their own weight, their own place on the list of recipients.
/// Each is a proposal and nothing else, and one vote of three settles none of
/// them. The version before this one let an admin key do all four directly.
#[test]
fn no_single_member_can_move_the_money_or_change_the_rules() {
    let f = setup(strict());
    f.env.mock_all_auths();

    let grabs = [
        // Pay themselves. Not on the list of recipients, so refused outright.
        Action::Pay(Payment {
            token: f.token.clone(),
            to: f.ada.clone(),
            amount: 1_000_000,
        }),
    ];
    for action in grabs {
        let err = refused(f.client.try_propose(&f.ada, &action, &memo(&f.env)));
        assert_eq!(err, Error::RecipientNotAllowed);
    }

    let lone = [
        f.pay(1_000_000),
        Action::SetPolicy(Policy {
            quorum_bps: 1,
            approval_bps: 5_001,
            voting_period: 1,
            timelock: 0,
            spend_limit: 1_000_000,
            spend_window: 1,
        }),
        Action::SetMember(member(&f.ada, 1_000)),
        Action::AllowRecipient(f.ada.clone()),
    ];
    for action in lone {
        let id = f.client.propose(&f.ada, &action, &memo(&f.env));
        f.client.vote(&f.ada, &id, &true);

        // One of three is not settled, and cannot be carried out — now, or
        // once voting has closed, when it is rejected for want of a quorum.
        assert_eq!(f.client.proposal(&id).status, Status::Open);
        assert_eq!(refused(f.client.try_execute(&id)), Error::NotExecutable);

        f.at(3 * DAY);
        assert_eq!(refused(f.client.try_execute(&id)), Error::NotExecutable);
        assert_eq!(f.client.tally(&id), Status::Rejected);
        f.at(0);
    }

    // Nothing moved and nothing changed.
    assert_eq!(f.balance(&f.contract), 1_000_000);
    assert_eq!(f.balance(&f.ada), 0);
    assert_eq!(f.client.policy(), strict());
    assert_eq!(f.client.member_weight(&f.ada), 1);
    assert_eq!(f.client.allowlist(), vec![&f.env, f.payee.clone()]);
    // And the allowance for spending alone is what it was set to: nothing.
    assert_eq!(
        refused(f.client.try_spend(&f.ada, &f.token, &f.payee, &1)),
        Error::SpendLimitExceeded
    );
}

/// A rule is changed the way a payment is made.
#[test]
fn the_rules_change_by_proposal_and_only_once_it_has_passed_and_waited() {
    let f = setup(strict());
    let dee = Address::generate(&f.env);
    let supplier = Address::generate(&f.env);
    let looser = Policy {
        timelock: 2 * DAY,
        spend_limit: 500,
        spend_window: DAY,
        ..strict()
    };

    let changes = [
        Action::SetPolicy(looser.clone()),
        Action::SetMember(member(&dee, 2)),
        Action::AllowRecipient(supplier.clone()),
    ];
    for action in changes {
        let id = f.passed(&action);
        // Passed is not done. The timelock runs first.
        assert_eq!(f.client.proposal(&id).status, Status::Passed);
        assert_eq!(refused(f.client.try_execute(&id)), Error::NotExecutable);
        assert_eq!(f.client.policy(), strict());
        assert_eq!(f.client.member_weight(&dee), 0);
        assert_eq!(f.client.allowlist().len(), 1);
    }

    f.at(DAY);
    f.env.set_auths(&[]);
    for id in 1..=3u32 {
        f.client.execute(&id);
    }
    assert_eq!(f.client.policy(), looser);
    assert_eq!(f.client.member_weight(&dee), 2);
    assert_eq!(f.client.total_weight(), 5);
    assert_eq!(
        f.client.allowlist(),
        vec![&f.env, f.payee.clone(), supplier]
    );
}

/// The one way to make a treasury permanently unable to act, refused when it is
/// proposed rather than after a week of voting on it.
#[test]
fn a_change_that_would_strand_the_treasury_is_refused() {
    let env = Env::default();
    let only = Address::generate(&env);
    let contract = env.register(
        DaoTreasury,
        (
            strict(),
            vec![&env, member(&only, 1)],
            Vec::<Address>::new(&env),
        ),
    );
    let client = DaoTreasuryClient::new(&env, &contract);
    env.mock_all_auths();

    let err = refused(client.try_propose(&only, &Action::SetMember(member(&only, 0)), &memo(&env)));
    assert_eq!(err, Error::WouldLockOut);

    // A policy nobody could ever pass anything under is not one to vote on.
    let err = refused(client.try_propose(
        &only,
        &Action::SetPolicy(Policy {
            approval_bps: 5_000,
            ..strict()
        }),
        &memo(&env),
    ));
    assert_eq!(err, Error::InvalidPolicy);
}

// ---------------------------------------------------------------------------
// Proposing and voting
// ---------------------------------------------------------------------------

#[test]
fn only_a_member_proposes() {
    let f = setup(strict());
    let stranger = Address::generate(&f.env);
    f.env.mock_all_auths();

    let err = refused(f.client.try_propose(&stranger, &f.pay(100), &memo(&f.env)));
    assert_eq!(err, Error::NotMember);
}

/// Without blanket mocking: Bo is a member, and a proposal in Bo's name signed
/// by Ada is a proposal Bo did not make.
#[test]
fn a_proposal_needs_its_proposers_signature() {
    let f = setup(strict());

    f.env.mock_auths(&[MockAuth {
        address: &f.ada,
        invoke: &MockAuthInvoke {
            contract: &f.contract,
            fn_name: "propose",
            args: (f.bo.clone(), f.pay(100), memo(&f.env)).into_val(&f.env),
            sub_invokes: &[],
        },
    }]);
    let attempt = f.client.try_propose(&f.bo, &f.pay(100), &memo(&f.env));
    assert!(attempt.is_err(), "one member proposed in another's name");
    assert_eq!(f.client.proposal_count(), 0);
}

#[test]
fn a_payment_that_could_not_be_made_is_refused_when_it_is_proposed() {
    let f = setup(strict());
    f.env.mock_all_auths();
    let unlisted = Address::generate(&f.env);

    let to_stranger = Action::Pay(Payment {
        token: f.token.clone(),
        to: unlisted,
        amount: 100,
    });
    assert_eq!(
        refused(f.client.try_propose(&f.ada, &to_stranger, &memo(&f.env))),
        Error::RecipientNotAllowed
    );
    for amount in [0i128, -5] {
        assert_eq!(
            refused(f.client.try_propose(&f.ada, &f.pay(amount), &memo(&f.env))),
            Error::InvalidAmount
        );
    }
}

#[test]
fn a_member_votes_once() {
    let f = setup(strict());
    f.env.mock_all_auths();
    let id = f.client.propose(&f.ada, &f.pay(100), &memo(&f.env));

    assert_eq!(f.client.voted(&id, &f.ada), None);
    f.client.vote(&f.ada, &id, &false);
    assert_eq!(f.client.voted(&id, &f.ada), Some(false));

    assert_eq!(
        refused(f.client.try_vote(&f.ada, &id, &true)),
        Error::AlreadyVoted
    );
    let p = f.client.proposal(&id);
    assert_eq!((p.yes, p.no), (0, 1));
}

/// Without blanket mocking: a vote in Bo's name, signed by Ada.
#[test]
fn a_vote_needs_the_voters_signature() {
    let f = setup(strict());
    f.env.mock_all_auths();
    let id = f.client.propose(&f.ada, &f.pay(100), &memo(&f.env));

    f.env.mock_auths(&[MockAuth {
        address: &f.ada,
        invoke: &MockAuthInvoke {
            contract: &f.contract,
            fn_name: "vote",
            args: (f.bo.clone(), id, true).into_val(&f.env),
            sub_invokes: &[],
        },
    }]);
    assert!(
        f.client.try_vote(&f.bo, &id, &true).is_err(),
        "one member voted as another"
    );
    assert_eq!(f.client.proposal(&id).yes, 0);
}

#[test]
fn a_stranger_does_not_vote() {
    let f = setup(strict());
    f.env.mock_all_auths();
    let id = f.client.propose(&f.ada, &f.pay(100), &memo(&f.env));
    let stranger = Address::generate(&f.env);

    assert_eq!(
        refused(f.client.try_vote(&stranger, &id, &true)),
        Error::NotMember
    );
}

#[test]
fn voting_closes() {
    let f = setup(strict());
    f.env.mock_all_auths();
    let id = f.client.propose(&f.ada, &f.pay(100), &memo(&f.env));

    f.at(DAY);
    assert_eq!(
        refused(f.client.try_vote(&f.bo, &id, &true)),
        Error::NotOpen
    );
}

/// Quorum is how many turned up; approval is how many of those agreed.
#[test]
fn quorum_and_approval_are_two_different_questions() {
    // Five members, so that a proposal can have a quorum and not a majority,
    // or a majority of too few.
    let env = Env::default();
    env.ledger().set_timestamp(START);
    let people: std::vec::Vec<Address> = (0..5).map(|_| Address::generate(&env)).collect();
    let mut members = Vec::new(&env);
    for p in &people {
        members.push_back(member(p, 1));
    }
    let payee = Address::generate(&env);
    let contract = env.register(DaoTreasury, (strict(), members, vec![&env, payee.clone()]));
    let client = DaoTreasuryClient::new(&env, &contract);
    let token = env
        .register_stellar_asset_contract_v2(Address::generate(&env))
        .address();
    env.mock_all_auths();
    let pay = Action::Pay(Payment {
        token,
        to: payee,
        amount: 1,
    });

    // One for, none against: unanimous, and nowhere near a quorum of five.
    let few = client.propose(&people[0], &pay, &memo(&env));
    client.vote(&people[0], &few, &true);

    // Two for, two against: a quorum, and not sixty per cent of it.
    let split = client.propose(&people[0], &pay, &memo(&env));
    client.vote(&people[0], &split, &true);
    client.vote(&people[1], &split, &true);
    client.vote(&people[2], &split, &false);
    client.vote(&people[3], &split, &false);

    // Two for, one against: a quorum of three, and two thirds of it.
    let enough = client.propose(&people[0], &pay, &memo(&env));
    client.vote(&people[0], &enough, &true);
    client.vote(&people[1], &enough, &true);
    client.vote(&people[2], &enough, &false);

    // None of them is settled while the votes not yet cast could change it.
    for id in [few, split, enough] {
        assert_eq!(client.proposal(&id).status, Status::Open, "proposal {id}");
    }

    env.ledger().set_timestamp(START + DAY);
    assert_eq!(client.tally(&few), Status::Rejected);
    assert_eq!(client.tally(&split), Status::Rejected);
    assert_eq!(client.tally(&enough), Status::Passed);
}

// ---------------------------------------------------------------------------
// Settling early
// ---------------------------------------------------------------------------

/// Two of three in favour cannot be outvoted by the third. Waiting for the
/// voting window to close would be waiting for a vote that cannot matter.
#[test]
fn an_outcome_that_cannot_change_is_settled_at_once() {
    let f = setup(strict());
    f.env.mock_all_auths();
    let id = f.client.propose(&f.ada, &f.pay(100), &memo(&f.env));

    f.client.vote(&f.ada, &id, &true);
    assert_eq!(
        f.client.proposal(&id).status,
        Status::Open,
        "one of three settled it"
    );

    f.at(3_600);
    f.client.vote(&f.bo, &id, &true);
    let p = f.client.proposal(&id);
    assert_eq!(p.status, Status::Passed);
    // The timelock runs in full from the moment it was settled, an hour in.
    assert_eq!(p.executable_at, START + 3_600 + DAY);
    // And the third member's vote is no longer taken.
    assert_eq!(
        refused(f.client.try_vote(&f.cy, &id, &false)),
        Error::NotOpen
    );
}

#[test]
fn a_proposal_that_can_no_longer_pass_is_closed_at_once() {
    let f = setup(strict());
    f.env.mock_all_auths();
    let id = f.client.propose(&f.ada, &f.pay(100), &memo(&f.env));

    f.client.vote(&f.ada, &id, &false);
    assert_eq!(f.client.proposal(&id).status, Status::Open);
    f.client.vote(&f.bo, &id, &false);
    assert_eq!(f.client.proposal(&id).status, Status::Rejected);
    assert_eq!(refused(f.client.try_execute(&id)), Error::NotExecutable);
}

/// Where a quorum asks for more than approval does, staying away is still a way
/// to stop a proposal. Two of three in favour is enough agreement here, and not
/// yet enough turnout — so it is not settled on agreement alone.
#[test]
fn enough_in_favour_is_not_settled_before_enough_have_voted() {
    let f = setup(Policy {
        quorum_bps: 10_000,
        approval_bps: 6_000,
        ..strict()
    });
    f.env.mock_all_auths();

    let left = f.client.propose(&f.ada, &f.pay(100), &memo(&f.env));
    let joined = f.client.propose(&f.ada, &f.pay(100), &memo(&f.env));
    for id in [left, joined] {
        f.client.vote(&f.ada, &id, &true);
        f.client.vote(&f.bo, &id, &true);
        assert_eq!(f.client.proposal(&id).status, Status::Open, "proposal {id}");
        assert_eq!(refused(f.client.try_tally(&id)), Error::Undecided);
    }

    // The third turns up to one, votes against, and by doing so makes the
    // quorum that lets it pass.
    f.client.vote(&f.cy, &joined, &false);
    assert_eq!(f.client.proposal(&joined).status, Status::Passed);

    // And stays away from the other, which fails for want of one.
    f.at(DAY);
    assert_eq!(f.client.tally(&left), Status::Rejected);
}

/// Settling early never shortens the wait. That wait is the window in which the
/// rest of a DAO notices that something which passed should not have.
#[test]
fn settling_early_does_not_shorten_the_timelock() {
    let f = setup(strict());
    let id = f.passed(&f.pay(100));

    // Settled at the start. A full timelock from then, to the second.
    f.at(DAY - 1);
    assert_eq!(refused(f.client.try_execute(&id)), Error::NotExecutable);
    assert_eq!(f.balance(&f.payee), 0);

    f.at(DAY);
    f.client.execute(&id);
    assert_eq!(f.balance(&f.payee), 100);
}

/// A proposal nobody settles early still becomes executable when it would have:
/// at the end of voting plus the timelock, with no call to tally in between.
#[test]
fn a_proposal_that_passes_at_the_close_can_be_executed_after_its_timelock() {
    // Quorum of two thirds and approval of all who voted, so that two votes
    // of three in favour is enough to pass at the close and not enough to
    // settle it early.
    let f = setup(Policy {
        quorum_bps: 6_000,
        approval_bps: 10_000,
        ..strict()
    });
    f.env.mock_all_auths();
    let id = f.client.propose(&f.ada, &f.pay(250), &memo(&f.env));
    f.client.vote(&f.ada, &id, &true);
    f.client.vote(&f.bo, &id, &true);
    assert_eq!(f.client.proposal(&id).status, Status::Open);

    f.at(2 * DAY - 1);
    assert_eq!(refused(f.client.try_execute(&id)), Error::NotExecutable);

    f.at(2 * DAY);
    f.client.execute(&id);
    assert_eq!(f.client.proposal(&id).status, Status::Executed);
    assert_eq!(f.balance(&f.payee), 250);
    assert_eq!(f.balance(&f.contract), 999_750);
}

// ---------------------------------------------------------------------------
// Carrying out
// ---------------------------------------------------------------------------

/// The claim the module comment makes, tested with no auth mocked at all so it
/// cannot pass because of a fixture. A contract whose funds need a specific
/// person online is a contract with a hostage — and stelfin's uptime must never
/// be a condition of a DAO spending its own money.
#[test]
fn execute_needs_nobodys_signature() {
    let f = setup(strict());
    let id = f.passed(&f.pay(100));
    f.at(DAY);

    // No signatures available at all. Anyone at all can carry this out.
    f.env.set_auths(&[]);
    f.client.execute(&id);

    assert_eq!(f.client.proposal(&id).status, Status::Executed);
    assert_eq!(f.balance(&f.payee), 100);
}

#[test]
fn a_proposal_executes_once() {
    let f = setup(strict());
    let id = f.passed(&f.pay(100));
    f.at(DAY);

    f.client.execute(&id);
    assert_eq!(refused(f.client.try_execute(&id)), Error::NotExecutable);
    assert_eq!(f.balance(&f.payee), 100, "it paid twice");
}

/// A payment the treasury cannot cover is not carried out, is not marked as if
/// it had been, and can be carried out once it can.
#[test]
fn a_payment_the_treasury_cannot_cover_waits_until_it_can() {
    let f = setup(strict());
    let id = f.passed(&f.pay(1_000_001));
    f.at(DAY);

    // This contract's refusal, and not whatever number the token gave its own.
    assert_eq!(refused(f.client.try_execute(&id)), Error::TransferFailed);
    assert_eq!(f.client.proposal(&id).status, Status::Passed);
    assert_eq!(f.balance(&f.payee), 0);

    f.env.mock_all_auths();
    token::StellarAssetClient::new(&f.env, &f.token).mint(&f.contract, &1);
    f.env.set_auths(&[]);
    f.client.execute(&id);
    assert_eq!(f.client.proposal(&id).status, Status::Executed);
    assert_eq!(f.balance(&f.payee), 1_000_001);
}

/// What the timelock is for. A payment has passed and is waiting; the members
/// decide the recipient should not be paid after all. Taking them off the list
/// needs the votes and does not wait out a timelock of its own — if it did, it
/// could never land before the payment it was meant to stop.
#[test]
fn a_recipient_removed_during_the_timelock_is_not_paid() {
    let f = setup(strict());
    let payment = f.passed(&f.pay(100));

    f.at(3_600);
    let removal = f.passed(&Action::DenyRecipient(f.payee.clone()));
    // Carried out the moment it is decided, an hour into a day's timelock.
    f.client.execute(&removal);
    assert_eq!(f.client.allowlist().len(), 0);

    f.at(DAY);
    assert_eq!(
        refused(f.client.try_execute(&payment)),
        Error::RecipientNotAllowed
    );
    assert_eq!(f.balance(&f.payee), 0);
    // It was not marked done by an attempt that did nothing.
    assert_eq!(f.client.proposal(&payment).status, Status::Passed);
}

/// The other thing it is for, and the one that works for a change to the rules
/// as well as for a payment: the members stop the proposal itself.
#[test]
fn the_members_can_stop_a_proposal_that_has_passed() {
    let f = setup(strict());
    let dee = Address::generate(&f.env);
    let change = f.passed(&Action::SetMember(member(&dee, 100)));

    // An hour into the timelock, Bo has thought again and Cy never agreed.
    f.at(3_600);
    let stop = f
        .client
        .propose(&f.bo, &Action::Revoke(change), &memo(&f.env));
    f.client.vote(&f.bo, &stop, &true);
    // One member does not stop what the members passed.
    assert_eq!(refused(f.client.try_execute(&stop)), Error::NotExecutable);
    assert_eq!(f.client.proposal(&change).status, Status::Passed);

    f.client.vote(&f.cy, &stop, &true);
    // No timelock of its own, and nobody's signature.
    f.env.set_auths(&[]);
    f.client.execute(&stop);
    assert_eq!(f.client.proposal(&change).status, Status::Cancelled);

    f.at(2 * DAY);
    assert_eq!(refused(f.client.try_execute(&change)), Error::NotExecutable);
    assert_eq!(f.client.member_weight(&dee), 0);
    assert_eq!(f.client.total_weight(), 3);
}

/// The check made when a member change is proposed is made again when it is
/// carried out. Two removals, each safe on its own when proposed, cannot both
/// be carried out: the second would leave the treasury with nobody to act.
#[test]
fn a_change_that_would_strand_the_treasury_is_refused_when_it_is_carried_out() {
    let env = Env::default();
    env.ledger().set_timestamp(START);
    let ada = Address::generate(&env);
    let bo = Address::generate(&env);
    let contract = env.register(
        DaoTreasury,
        (
            strict(),
            vec![&env, member(&ada, 1), member(&bo, 1)],
            Vec::<Address>::new(&env),
        ),
    );
    let client = DaoTreasuryClient::new(&env, &contract);

    env.mock_all_auths();
    let [first, second] = [&ada, &bo].map(|who| {
        let id = client.propose(&ada, &Action::SetMember(member(who, 0)), &memo(&env));
        client.vote(&ada, &id, &true);
        client.vote(&bo, &id, &true);
        id
    });
    assert_eq!(client.proposal(&first).status, Status::Passed);
    assert_eq!(client.proposal(&second).status, Status::Passed);

    env.ledger().set_timestamp(START + DAY);
    env.set_auths(&[]);
    client.execute(&first);
    assert_eq!(client.proposal(&first).status, Status::Executed);
    assert_eq!(client.member_weight(&ada), 0);
    assert_eq!(client.member_weight(&bo), 1);
    assert_eq!(client.total_weight(), 1);
    assert_eq!(client.members(), vec![&env, bo.clone()]);

    assert_eq!(refused(client.try_execute(&second)), Error::WouldLockOut);
    // A refused execution leaves the proposal and membership alone.
    assert_eq!(client.proposal(&second).status, Status::Passed);
    assert_eq!(client.member_weight(&bo), 1);
    assert_eq!(client.total_weight(), 1);
    assert_eq!(client.members(), vec![&env, bo.clone()]);

    // The member left can still vote to stop the change that would strand it.
    env.mock_all_auths();
    let stop = client.propose(&bo, &Action::Revoke(second), &memo(&env));
    client.vote(&bo, &stop, &true);
    assert_eq!(client.proposal(&stop).status, Status::Passed);

    env.set_auths(&[]);
    client.execute(&stop);
    assert_eq!(client.proposal(&second).status, Status::Cancelled);
    assert_eq!(refused(client.try_execute(&second)), Error::NotExecutable);
    assert_eq!(client.member_weight(&bo), 1);
    assert_eq!(client.total_weight(), 1);
    assert_eq!(client.members(), vec![&env, bo]);
}

#[test]
fn there_is_nothing_to_stop_once_a_proposal_has_been_carried_out() {
    let f = setup(strict());
    let payment = f.passed(&f.pay(100));
    let stop = f.passed(&Action::Revoke(payment));

    // Nobody carried the stop out, and the payment's timelock ran.
    f.at(DAY);
    f.client.execute(&payment);
    assert_eq!(refused(f.client.try_execute(&stop)), Error::NothingToRevoke);
    assert_eq!(f.client.proposal(&payment).status, Status::Executed);
    assert_eq!(f.balance(&f.payee), 100);

    // Nor is there anything to propose against, or against one that never was.
    f.env.mock_all_auths();
    assert_eq!(
        refused(
            f.client
                .try_propose(&f.ada, &Action::Revoke(payment), &memo(&f.env))
        ),
        Error::NothingToRevoke
    );
    assert_eq!(
        refused(
            f.client
                .try_propose(&f.ada, &Action::Revoke(99), &memo(&f.env))
        ),
        Error::UnknownProposal
    );
}

/// Removing a recipient still takes the votes. One member cannot do it.
#[test]
fn removing_a_recipient_still_needs_the_votes() {
    let f = setup(strict());
    f.env.mock_all_auths();
    let id = f.client.propose(
        &f.ada,
        &Action::DenyRecipient(f.payee.clone()),
        &memo(&f.env),
    );
    f.client.vote(&f.ada, &id, &true);

    assert_eq!(refused(f.client.try_execute(&id)), Error::NotExecutable);
    assert_eq!(f.client.allowlist().len(), 1);
}

/// Whoever made a proposal may withdraw it, and nobody else.
#[test]
fn only_its_proposer_withdraws_a_proposal() {
    let f = setup(strict());
    f.env.mock_all_auths();
    let id = f.client.propose(&f.ada, &f.pay(100), &memo(&f.env));

    // Another member, with every signature granted: it is not theirs.
    assert_eq!(refused(f.client.try_cancel(&f.bo, &id)), Error::NotProposer);

    // In the proposer's name, signed by somebody else.
    f.env.mock_auths(&[MockAuth {
        address: &f.bo,
        invoke: &MockAuthInvoke {
            contract: &f.contract,
            fn_name: "cancel",
            args: (f.ada.clone(), id).into_val(&f.env),
            sub_invokes: &[],
        },
    }]);
    assert!(
        f.client.try_cancel(&f.ada, &id).is_err(),
        "withdrawn without its proposer"
    );
    assert_eq!(f.client.proposal(&id).status, Status::Open);

    f.env.mock_all_auths();
    f.client.cancel(&f.ada, &id);
    assert_eq!(f.client.proposal(&id).status, Status::Cancelled);
    assert_eq!(
        refused(f.client.try_vote(&f.bo, &id, &true)),
        Error::NotOpen
    );
    assert_eq!(refused(f.client.try_cancel(&f.ada, &id)), Error::NotOpen);
}

// ---------------------------------------------------------------------------
// Spending without a proposal
// ---------------------------------------------------------------------------

#[test]
fn spending_alone_is_off_until_the_members_turn_it_on() {
    let f = setup(strict());
    f.env.mock_all_auths();

    assert_eq!(f.client.spendable(), 0);
    assert_eq!(
        refused(f.client.try_spend(&f.ada, &f.token, &f.payee, &1)),
        Error::SpendLimitExceeded
    );

    // By vote, like any other change to the policy.
    let id = f.passed(&Action::SetPolicy(Policy {
        spend_limit: 500,
        spend_window: DAY,
        ..strict()
    }));
    f.at(DAY);
    f.client.execute(&id);

    f.client.spend(&f.ada, &f.token, &f.payee, &200);
    assert_eq!(f.balance(&f.payee), 200);
    assert_eq!(f.client.spendable(), 300);
}

/// The one thing a member can do alone, and what bounds it: an amount the
/// members set, to somebody the members allowed.
#[test]
fn what_one_member_can_spend_is_bounded_by_what_was_voted() {
    let f = setup(Policy {
        spend_limit: 500,
        spend_window: DAY,
        ..strict()
    });
    f.env.mock_all_auths();
    let unlisted = Address::generate(&f.env);

    f.client.spend(&f.ada, &f.token, &f.payee, &300);
    assert_eq!(
        refused(f.client.try_spend(&f.ada, &f.token, &f.payee, &201)),
        Error::SpendLimitExceeded
    );
    // Another member draws on the same window, not one of their own.
    assert_eq!(
        refused(f.client.try_spend(&f.bo, &f.token, &f.payee, &201)),
        Error::SpendLimitExceeded
    );
    assert_eq!(
        refused(f.client.try_spend(&f.ada, &f.token, &unlisted, &1)),
        Error::RecipientNotAllowed
    );
    assert_eq!(
        refused(f.client.try_spend(&f.ada, &f.token, &f.ada, &1)),
        Error::RecipientNotAllowed
    );
    for amount in [0i128, -1] {
        assert_eq!(
            refused(f.client.try_spend(&f.ada, &f.token, &f.payee, &amount)),
            Error::InvalidAmount
        );
    }
    assert_eq!(f.balance(&f.payee), 300);
}

/// The spend limit is one number and one window, whatever is spent. It is not a
/// limit per token: a treasury holding two tokens shares one allowance between
/// them, counted in each token's smallest unit. This pins that, so a change to it
/// is a decision and not an accident. See issue #15 for the per-token design.
#[test]
fn one_spend_window_is_shared_by_every_token() {
    let f = setup(Policy {
        spend_limit: 500,
        spend_window: DAY,
        ..strict()
    });
    f.env.mock_all_auths();

    // A second token in the same treasury, with plenty of it.
    let other = f
        .env
        .register_stellar_asset_contract_v2(Address::generate(&f.env))
        .address();
    token::StellarAssetClient::new(&f.env, &other).mint(&f.contract, &1_000_000);
    let other_balance = |of: &Address| token::Client::new(&f.env, &other).balance(of);

    // 300 of the first token uses 300 of the one allowance.
    f.client.spend(&f.ada, &f.token, &f.payee, &300);
    assert_eq!(f.client.spendable(), 200);

    // So 201 of the second token is refused, though none of it has been spent,
    assert_eq!(
        refused(f.client.try_spend(&f.bo, &other, &f.payee, &201)),
        Error::SpendLimitExceeded
    );
    assert_eq!(other_balance(&f.payee), 0);
    // and what is left of the allowance can be spent in either.
    f.client.spend(&f.bo, &other, &f.payee, &200);
    assert_eq!(other_balance(&f.payee), 200);
    assert_eq!(f.client.spendable(), 0);
    assert_eq!(
        refused(f.client.try_spend(&f.ada, &f.token, &f.payee, &1)),
        Error::SpendLimitExceeded
    );

    // When the window turns over, the one allowance comes back for both.
    f.at(DAY + 1);
    assert_eq!(f.client.spendable(), 500);
    f.client.spend(&f.ada, &other, &f.payee, &500);
    assert_eq!(
        refused(f.client.try_spend(&f.ada, &f.token, &f.payee, &1)),
        Error::SpendLimitExceeded
    );
    assert_eq!(f.balance(&f.payee), 300);
    assert_eq!(other_balance(&f.payee), 700);
}

/// A spend that did not happen has not used any of the window up.
#[test]
fn a_spend_the_treasury_cannot_cover_uses_none_of_the_allowance() {
    let f = setup(Policy {
        spend_limit: 5_000_000,
        spend_window: DAY,
        ..strict()
    });
    f.env.mock_all_auths();

    assert_eq!(
        refused(f.client.try_spend(&f.ada, &f.token, &f.payee, &1_000_001)),
        Error::TransferFailed
    );
    assert_eq!(f.client.spendable(), 5_000_000);
    assert_eq!(f.balance(&f.payee), 0);
}

#[test]
fn the_spend_window_rolls_over() {
    let f = setup(Policy {
        spend_limit: 500,
        spend_window: DAY,
        ..strict()
    });
    f.env.mock_all_auths();

    f.client.spend(&f.ada, &f.token, &f.payee, &500);
    assert_eq!(f.client.spendable(), 0);

    f.at(DAY - 1);
    assert_eq!(
        refused(f.client.try_spend(&f.ada, &f.token, &f.payee, &1)),
        Error::SpendLimitExceeded
    );

    f.at(DAY);
    assert_eq!(f.client.spendable(), 500);
    f.client.spend(&f.bo, &f.token, &f.payee, &500);
    assert_eq!(f.balance(&f.payee), 1_000);
}

/// Spending needs a member's own signature.
#[test]
fn a_spend_needs_the_members_signature() {
    let f = setup(Policy {
        spend_limit: 500,
        spend_window: DAY,
        ..strict()
    });

    f.env.mock_auths(&[MockAuth {
        address: &f.cy,
        invoke: &MockAuthInvoke {
            contract: &f.contract,
            fn_name: "spend",
            args: (f.ada.clone(), f.token.clone(), f.payee.clone(), 100i128).into_val(&f.env),
            sub_invokes: &[],
        },
    }]);
    let attempt = f.client.try_spend(&f.ada, &f.token, &f.payee, &100);
    assert!(attempt.is_err(), "one member spent in another's name");
    assert_eq!(f.balance(&f.payee), 0);

    let stranger = Address::generate(&f.env);
    f.env.mock_all_auths();
    assert_eq!(
        refused(f.client.try_spend(&stranger, &f.token, &f.payee, &100)),
        Error::NotMember
    );
}

// ---------------------------------------------------------------------------
// What it says happened, and staying alive
// ---------------------------------------------------------------------------

/// A treasury's history is readable from the ledger: each change of state says
/// so, and only this contract's own events are counted here.
#[test]
fn every_change_of_state_is_published() {
    let f = setup(strict());
    f.env.mock_all_auths();
    let ours = |f: &Fixture| {
        f.env
            .events()
            .all()
            .filter_by_contract(&f.contract)
            .events()
            .len()
    };

    let id = f.client.propose(&f.ada, &f.pay(100), &memo(&f.env));
    assert_eq!(ours(&f), 1, "proposing");

    f.client.vote(&f.ada, &id, &true);
    assert_eq!(ours(&f), 1, "a vote that settles nothing");

    f.client.vote(&f.bo, &id, &true);
    assert_eq!(ours(&f), 2, "the vote, and the decision it made");

    f.at(DAY);
    f.client.execute(&id);
    assert_eq!(ours(&f), 1, "carrying it out");
}

/// Anyone can keep a treasury alive, and it changes nothing else: its rules, who
/// its members are and whom it may pay all last as long as each other.
#[test]
fn anyone_can_keep_a_treasury_alive() {
    let f = setup(strict());
    f.env.set_auths(&[]);
    let lifetimes = |f: &Fixture| {
        f.env.as_contract(&f.contract, || {
            [
                f.env.storage().instance().get_ttl(),
                f.env
                    .storage()
                    .persistent()
                    .get_ttl(&Key::Member(f.cy.clone())),
                f.env
                    .storage()
                    .persistent()
                    .get_ttl(&Key::Allowed(f.payee.clone())),
            ]
        })
    };
    // The premise: a member who has never taken part has a place that would
    // lapse long before the treasury itself.
    assert!(lifetimes(&f)[1] < KEEP_LEDGERS / 2);

    f.client.bump();
    assert_eq!(lifetimes(&f), [KEEP_LEDGERS; 3]);
    assert_eq!(f.client.policy(), strict());
    assert_eq!(f.client.total_weight(), 3);
}

// ---------------------------------------------------------------------------
// How it looks from outside
// ---------------------------------------------------------------------------

/// The exact bytes this contract's values travel as.
///
/// Three programs have to agree about them: this one, the server that builds
/// the calls, and the page a member signs on, which reads a call back out of
/// the envelope and says in words what it does. Each checks itself against the
/// same file, so a field renamed or reordered here turns two other suites red
/// instead of turning a signing page into one that misreads what it shows.
///
/// `UPDATE_GOLDEN=1 cargo test` rewrites the file. Doing that is a statement
/// that the other two have been changed to match.
#[test]
fn its_values_are_encoded_the_way_the_golden_file_says() {
    use soroban_sdk::xdr::ToXdr;
    use soroban_sdk::{IntoVal, Val};
    use std::string::String;

    let env = Env::default();
    let ada = Address::from_str(
        &env,
        "GDKQYYPKNOHKK6W5JVT57WZDEWHQY5IQYLZHFNXS2326H7ROC5ZU5763",
    );
    let payee = Address::from_str(
        &env,
        "GBBD47IF6LWK7P7MDEVSCWR7DPUWV3NY3DTQEVFL4NAT4AQH3ZLLFLA5",
    );
    let token = Address::from_str(
        &env,
        "CBIELTK6YBZJU5UP2WWQEUCYKLPU6AUNZ2BQ4WWFEIE3USCIHMXQDAMA",
    );

    let policy = Policy {
        quorum_bps: 5_000,
        approval_bps: 6_000,
        voting_period: 259_200,
        timelock: 86_400,
        spend_limit: 2_500_000_000,
        spend_window: 86_400,
    };
    let pay = Action::Pay(Payment {
        token: token.clone(),
        to: payee.clone(),
        amount: 12_500_000_000,
    });
    let proposal = crate::types::Proposal {
        id: 3,
        proposer: ada.clone(),
        action: pay.clone(),
        memo: memo(&env),
        status: Status::Passed,
        closes_at: 1_700_086_400,
        executable_at: 1_700_090_000,
        yes: 2,
        no: 1,
    };

    let hex = |value: Val| -> String {
        let mut out = String::new();
        for byte in value.to_xdr(&env).iter() {
            out.push_str(&std::format!("{byte:02x}"));
        }
        out
    };
    let values: [(&str, Val); 13] = [
        ("policy", policy.clone().into_val(&env)),
        ("member", member(&ada, 2).into_val(&env)),
        (
            "members",
            vec![&env, member(&ada, 2), member(&payee, 1)].into_val(&env),
        ),
        (
            "addresses",
            vec![&env, payee.clone(), ada.clone()].into_val(&env),
        ),
        ("action_pay", pay.into_val(&env)),
        (
            "action_set_policy",
            Action::SetPolicy(policy).into_val(&env),
        ),
        (
            "action_set_member",
            Action::SetMember(member(&payee, 0)).into_val(&env),
        ),
        (
            "action_allow_recipient",
            Action::AllowRecipient(payee.clone()).into_val(&env),
        ),
        (
            "action_deny_recipient",
            Action::DenyRecipient(payee).into_val(&env),
        ),
        ("action_revoke", Action::Revoke(7).into_val(&env)),
        ("status_passed", Status::Passed.into_val(&env)),
        ("memo", memo(&env).into_val(&env)),
        ("proposal", proposal.into_val(&env)),
    ];

    let mut ours = String::new();
    for (name, value) in values {
        ours.push_str(name);
        ours.push('\t');
        ours.push_str(&hex(value));
        ours.push('\n');
    }

    let path = std::path::Path::new(env!("CARGO_MANIFEST_DIR")).join("testdata/abi.tsv");
    if std::env::var("UPDATE_GOLDEN").is_ok() {
        std::fs::write(&path, &ours).expect("write the golden file");
    }
    let golden = std::fs::read_to_string(&path).expect("read the golden file");
    assert_eq!(
        ours, golden,
        "the encoding has changed: see the comment on this test"
    );
}

/// How big a treasury can grow before a call stops fitting in a transaction.
///
/// Several paths cost more as a treasury grows: settling a proposal reads and
/// renews every member's weight, on every vote and on a tally; `bump` renews
/// every member and every allowed recipient; and the constructor writes one
/// entry for each of them. Past some size a vote or a `bump` exceeds the
/// network's per-transaction limits and fails for everyone, and the treasury
/// cannot then vote to shrink itself either.
///
/// These measure each such call and fail if the maximum written in
/// `docs/architecture.md` ("How big a `dao_treasury` can grow") stops fitting
/// with the margin given there. The maximum is written there rather than in
/// `lib.rs` so that writing it down does not change the contract's WASM.
mod capacity {
    use super::*;

    /// Stellar's per-transaction limits, from "Resource limits & fees"
    /// (https://developers.stellar.org/docs/networks/resource-limits-fees, read
    /// 2026-12-22). They are the same as soroban-sdk 27.0.6's snapshot of the
    /// Mainnet settings (`InvocationResourceLimits::mainnet()`, 2026-07-10).
    mod limit {
        pub const INSTRUCTIONS: i64 = 400_000_000; // tx_max_instructions
        pub const MEMORY: i64 = 41_943_040; // tx_memory_limit
        pub const FOOTPRINT: u32 = 400; // tx_max_footprint_entries
        pub const DISK_READ_ENTRIES: u32 = 200; // tx_max_disk_read_entries
        pub const DISK_READ_BYTES: u32 = 200_000; // tx_max_disk_read_bytes
        pub const WRITE_ENTRIES: u32 = 200; // tx_max_write_ledger_entries
        pub const WRITE_BYTES: u32 = 132_096; // tx_max_write_bytes
        pub const EVENTS: u32 = 16_384; // tx_max_contract_events_size_bytes
    }

    /// The most members and allowed recipients, counted together, a treasury
    /// can hold and still vote, tally and `bump` within the margin.
    const MAX_HELD: u32 = 192;
    /// The most founders and recipients, counted together, a treasury can be
    /// created with. Lower than the above, because the constructor writes an
    /// entry for each; a treasury grows past it by vote, one entry at a time.
    const MAX_FOUNDING: u32 = 96;

    /// What one call used, from the test environment's cost estimate.
    #[derive(Clone, Debug)]
    struct Cost {
        call: &'static str,
        instructions: i64,
        mem_bytes: i64,
        /// Ledger entries in the footprint, each counted once: the host counts
        /// every entry it touches as one read, from memory or from disk, and a
        /// written entry as a write as well.
        entries: u32,
        disk_read_entries: u32,
        write_entries: u32,
        disk_read_bytes: u32,
        write_bytes: u32,
        events_bytes: u32,
    }

    fn cost(env: &Env, call: &'static str) -> Cost {
        let r = env.cost_estimate().resources();
        Cost {
            call,
            instructions: r.instructions,
            mem_bytes: r.mem_bytes,
            entries: r.disk_read_entries + r.memory_read_entries,
            disk_read_entries: r.disk_read_entries,
            write_entries: r.write_entries,
            disk_read_bytes: r.disk_read_bytes,
            write_bytes: r.write_bytes,
            events_bytes: r.contract_events_size_bytes,
        }
    }

    fn find<'c>(costs: &'c [Cost], call: &str) -> &'c Cost {
        costs.iter().find(|c| c.call == call).expect(call)
    }

    /// A treasury of `members` members of weight one and `allowed` recipients,
    /// taken through every call the issue names: setup, propose, the vote that
    /// settles, execute of a payment, spend, bump, and a tally after voting
    /// has closed.
    ///
    /// The environment's own limit check is off, so that a treasury too big to
    /// found can still be built here and its later calls measured; the limits
    /// are checked on what was measured instead. `wasm` runs the release build
    /// instead of the native contract, which is the only way the virtual
    /// machine's own cost is counted.
    fn measure(members: u32, allowed: u32, wasm: Option<&[u8]>) -> std::vec::Vec<Cost> {
        let env = Env::default();
        env.cost_estimate().disable_resource_limits();
        env.cost_estimate().budget().reset_unlimited();
        env.ledger().set_timestamp(START);

        let people: std::vec::Vec<Address> =
            (0..members).map(|_| Address::generate(&env)).collect();
        let mut founders = Vec::new(&env);
        for p in &people {
            founders.push_back(member(p, 1));
        }
        let mut payable = Vec::new(&env);
        for _ in 0..allowed {
            payable.push_back(Address::generate(&env));
        }
        let payee = payable.get(0).unwrap();
        let policy = Policy {
            spend_limit: 1_000,
            spend_window: DAY,
            ..strict()
        };
        let args = (policy, founders, payable);
        let contract = match wasm {
            Some(code) => env.register(code, args),
            None => env.register(DaoTreasury, args),
        };
        let mut out = std::vec![cost(&env, "setup")];

        let client = DaoTreasuryClient::new(&env, &contract);
        let token = env
            .register_stellar_asset_contract_v2(Address::generate(&env))
            .address();
        env.mock_all_auths();
        token::StellarAssetClient::new(&env, &token).mint(&contract, &1_000_000);

        let pay = Action::Pay(Payment {
            token: token.clone(),
            to: payee.clone(),
            amount: 10,
        });
        let id = client.propose(&people[0], &pay, &memo(&env));
        out.push(cost(&env, "propose"));

        // Everyone votes for; the vote that settles it is the one measured.
        // Every vote before it runs the same settling check over every
        // member's weight, so none costs less in entries.
        let mut settling = None;
        for p in &people {
            client.vote(p, &id, &true);
            let voted = cost(&env, "vote (settling)");
            if client.proposal(&id).status != Status::Open {
                settling = Some(voted);
                break;
            }
        }
        out.push(settling.expect("the vote never settled"));

        env.ledger().set_timestamp(START + 2 * DAY + 1);
        client.execute(&id);
        out.push(cost(&env, "execute (pay)"));

        client.spend(&people[0], &token, &payee, &10);
        out.push(cost(&env, "spend"));

        client.bump();
        out.push(cost(&env, "bump"));

        // A proposal nobody voted on, tallied once voting has closed: the
        // other path that reads every member's weight.
        let left = client.propose(&people[0], &pay, &memo(&env));
        env.ledger().set_timestamp(START + 4 * DAY);
        client.tally(&left);
        out.push(cost(&env, "tally (closed)"));
        out
    }

    /// Whether a call fits the per-transaction limits divided by `margin`:
    /// the footprint, writes, bytes and events by `storage`, which the test
    /// environment counts exactly, and instructions and memory by `compute`, which it
    /// undercounts for a native contract (no virtual machine).
    fn fits(c: &Cost, storage: i64, compute: i64) -> Result<(), std::string::String> {
        let checks: [(&str, i64, i64); 8] = [
            (
                "instructions",
                c.instructions,
                limit::INSTRUCTIONS / compute,
            ),
            ("memory bytes", c.mem_bytes, limit::MEMORY / compute),
            (
                "footprint entries",
                c.entries.into(),
                i64::from(limit::FOOTPRINT) / storage,
            ),
            (
                "disk read entries",
                c.disk_read_entries.into(),
                i64::from(limit::DISK_READ_ENTRIES) / storage,
            ),
            (
                "write entries",
                c.write_entries.into(),
                i64::from(limit::WRITE_ENTRIES) / storage,
            ),
            (
                "disk read bytes",
                c.disk_read_bytes.into(),
                i64::from(limit::DISK_READ_BYTES) / storage,
            ),
            (
                "write bytes",
                c.write_bytes.into(),
                i64::from(limit::WRITE_BYTES) / storage,
            ),
            (
                "event bytes",
                c.events_bytes.into(),
                i64::from(limit::EVENTS) / storage,
            ),
        ];
        for (what, used, allowed) in checks {
            if used > allowed {
                return Err(std::format!(
                    "{} uses {used} {what}, over {allowed}",
                    c.call
                ));
            }
        }
        Ok(())
    }

    /// The margin the documented maxima keep: half of every storage limit and
    /// a quarter of the compute ones.
    fn within_margin(c: &Cost) -> Result<(), std::string::String> {
        fits(c, 2, 4)
    }

    #[test]
    fn a_treasury_of_the_documented_size_can_still_vote_tally_and_bump() {
        let half = MAX_HELD / 2;
        for (members, allowed) in [(half, half), (MAX_HELD - 1, 1), (1, MAX_HELD - 1)] {
            for c in measure(members, allowed, None) {
                if c.call == "setup" {
                    // Founded bigger than it could be, to stand for a treasury
                    // that grew by vote: see the founding test below.
                    continue;
                }
                if let Err(why) = within_margin(&c) {
                    panic!("{members} members and {allowed} recipients: {why}");
                }
            }
        }
    }

    #[test]
    fn a_treasury_of_the_founding_size_can_be_created() {
        let half = MAX_FOUNDING / 2;
        for (members, allowed) in [(MAX_FOUNDING - 1, 1), (half, half), (1, MAX_FOUNDING - 1)] {
            let costs = measure(members, allowed, None);
            if let Err(why) = within_margin(find(&costs, "setup")) {
                panic!("founding {members} members and {allowed} recipients: {why}");
            }
        }
    }

    /// The measurement is not vacuous: what grows with the treasury grows by
    /// one entry for each member or recipient, and what does not, does not.
    #[test]
    fn what_grows_with_a_treasury_grows_by_an_entry_a_head() {
        let small = measure(3, 1, None);
        let half = MAX_HELD / 2;
        let big = measure(half, half, None);
        let grew = |call: &str| find(&big, call).entries - find(&small, call).entries;
        let added_members = half - 3;
        let added_allowed = half - 1;

        assert_eq!(grew("bump"), added_members + added_allowed);
        assert_eq!(grew("vote (settling)"), added_members);
        assert_eq!(grew("tally (closed)"), added_members);
        assert_eq!(grew("setup"), added_members + added_allowed);
        assert_eq!(
            find(&big, "setup").write_entries - find(&small, "setup").write_entries,
            added_members + added_allowed
        );
        for call in ["propose", "execute (pay)", "spend"] {
            assert_eq!(
                grew(call),
                0,
                "{call} should not read more as the treasury grows"
            );
        }
    }

    /// Past the limit, with no margin at all: a treasury of 200 members and
    /// 200 recipients cannot `bump`, which is the failure these guard against.
    #[test]
    fn past_the_limit_a_bump_does_not_fit_at_all() {
        let costs = measure(200, 200, None);
        let bump = find(&costs, "bump");
        assert!(bump.entries > limit::FOOTPRINT, "{bump:?}");
        assert!(fits(bump, 1, 1).is_err());
    }

    /// Prints the tables in the pull request for issue #14. Not run by
    /// default: it measures well past the documented maximum, and with the
    /// release WASM when it has been built (`make build-contracts`).
    ///
    ///   cargo test --manifest-path contracts/Cargo.toml -p dao-treasury \
    ///     capacity::table -- --ignored --nocapture
    #[test]
    #[ignore]
    fn table() {
        let wasm = std::fs::read(concat!(
            env!("CARGO_MANIFEST_DIR"),
            "/../target/wasm32v1-none/release/dao_treasury.wasm"
        ))
        .ok();
        let sizes = [
            (3, 1),
            (48, 48),
            (95, 1),
            (96, 96),
            (191, 1),
            (1, 191),
            (128, 128),
            (200, 200),
        ];
        for (label, code) in [("native", None), ("wasm", wasm.as_deref())] {
            if label == "wasm" && code.is_none() {
                std::println!("no release WASM built; skipping the WASM table");
                continue;
            }
            std::println!("\n{label}\n| members | recipients | call | footprint entries | writes | instructions | memory (bytes) | within margin |");
            std::println!("|---:|---:|---|---:|---:|---:|---:|---|");
            for (members, allowed) in sizes {
                for c in measure(members, allowed, code) {
                    let verdict = match (within_margin(&c), fits(&c, 1, 1)) {
                        (Ok(()), _) => "yes".into(),
                        (Err(why), Ok(())) => std::format!("no: {why}"),
                        (Err(_), Err(why)) => std::format!("**does not fit**: {why}"),
                    };
                    std::println!(
                        "| {members} | {allowed} | {} | {} | {} | {} | {} | {verdict} |",
                        c.call,
                        c.entries,
                        c.write_entries,
                        c.instructions,
                        c.mem_bytes
                    );
                }
            }
        }
    }
}

/// Property tests for the arithmetic that decides whether money moves.
///
/// Examples above pin what the authors thought of. These generate treasuries,
/// policies and histories the authors did not, and hold the contract to small
/// reference models written here, independently of `src/`. Case counts are kept
/// modest so `make test-contracts` stays quick in CI.
mod properties {
    use super::*;
    use crate::policy::needed;
    use proptest::prelude::*;

    /// The share `bps` of `total`, rounded up and never more than `total`,
    /// computed without the contract's code.
    fn share(total: u32, bps: u32) -> u32 {
        let product = total as u128 * bps as u128;
        product.div_ceil(10_000).min(total as u128) as u32
    }

    /// How a closed vote decides: quorum against all weight, then approval
    /// against the weight that voted.
    fn closed(policy: &Policy, total: u32, yes: u32, no: u32) -> Status {
        let cast = yes + no;
        if cast < share(total, policy.quorum_bps) || yes < share(cast, policy.approval_bps) {
            Status::Rejected
        } else {
            Status::Passed
        }
    }

    /// Every outcome a closed vote could still reach, given who has not voted:
    /// each of them for, against, or staying away.
    fn reachable(policy: &Policy, total: u32, yes: u32, no: u32, waiting: &[u32]) -> (bool, bool) {
        let (mut pass, mut reject) = (false, false);
        let ways = 3usize.pow(waiting.len() as u32);
        for mut way in 0..ways {
            let (mut y, mut n) = (yes, no);
            for weight in waiting {
                match way % 3 {
                    0 => y += weight,
                    1 => n += weight,
                    _ => {}
                }
                way /= 3;
            }
            match closed(policy, total, y, n) {
                Status::Passed => pass = true,
                _ => reject = true,
            }
            if pass && reject {
                break;
            }
        }
        (pass, reject)
    }

    fn a_treasury(
    ) -> impl Strategy<Value = (Policy, std::vec::Vec<u32>, std::vec::Vec<(usize, bool)>)> {
        (2usize..=10)
            .prop_flat_map(|n| {
                (
                    1u32..=10_000,
                    5_001u32..=10_000,
                    proptest::collection::vec(1u32..=1_000, n),
                    Just((0..n).collect::<std::vec::Vec<_>>()).prop_shuffle(),
                    proptest::collection::vec(any::<bool>(), n),
                    0..=n,
                )
            })
            .prop_map(
                |(quorum_bps, approval_bps, weights, order, ballots, voting)| {
                    let policy = Policy {
                        quorum_bps,
                        approval_bps,
                        ..strict()
                    };
                    let votes = order[..voting]
                        .iter()
                        .map(|&who| (who, ballots[who]))
                        .collect();
                    (policy, weights, votes)
                },
            )
    }

    proptest! {
        #![proptest_config(ProptestConfig::with_cases(64))]

        /// Settled before voting closes only when nothing still to be cast
        /// could change it, and as soon as that is so. If a proposal is no
        /// longer open, every way the rest could vote or stay away leads a
        /// closed vote to the same result; while it is open, two of them
        /// disagree. One left open by every vote is decided at the close
        /// exactly as the model decides it.
        #[test]
        fn settling_early_never_disagrees_with_the_closed_vote(
            (policy, weights, votes) in a_treasury()
        ) {
            let env = Env::default();
            env.ledger().set_timestamp(START);
            let people: std::vec::Vec<Address> = weights.iter().map(|_| Address::generate(&env)).collect();
            let mut members = Vec::new(&env);
            for (person, weight) in people.iter().zip(&weights) {
                members.push_back(member(person, *weight));
            }
            let payee = Address::generate(&env);
            let contract = env.register(DaoTreasury, (policy.clone(), members, vec![&env, payee.clone()]));
            let client = DaoTreasuryClient::new(&env, &contract);
            let token = env.register_stellar_asset_contract_v2(Address::generate(&env)).address();
            env.mock_all_auths();

            let total: u32 = weights.iter().sum();
            prop_assert_eq!(client.total_weight(), total);
            let id = client.propose(&people[0], &Action::Pay(Payment { token, to: payee, amount: 1 }), &memo(&env));

            let mut voted = std::vec![false; weights.len()];
            let mut settled = false;
            for (who, approve) in votes {
                client.vote(&people[who], &id, &approve);
                voted[who] = true;

                let p = client.proposal(&id);
                let waiting: std::vec::Vec<u32> = weights.iter().zip(&voted)
                    .filter(|(_, done)| !**done).map(|(w, _)| *w).collect();
                let (can_pass, can_fail) = reachable(&policy, total, p.yes, p.no, &waiting);
                match p.status {
                    Status::Open => prop_assert!(can_pass && can_fail,
                        "left open at {} for, {} against of {}, though only one outcome remains", p.yes, p.no, total),
                    Status::Passed => prop_assert!(can_pass && !can_fail,
                        "passed early at {} for, {} against of {}, but a closed vote could reject it", p.yes, p.no, total),
                    Status::Rejected => prop_assert!(can_fail && !can_pass,
                        "rejected early at {} for, {} against of {}, but a closed vote could pass it", p.yes, p.no, total),
                    other => prop_assert!(false, "settled as {:?}", other),
                }
                if p.status != Status::Open {
                    settled = true;
                    break;
                }
            }

            if !settled {
                let p = client.proposal(&id);
                env.ledger().set_timestamp(p.closes_at);
                prop_assert_eq!(client.tally(&id), closed(&policy, total, p.yes, p.no));
            }
        }
    }

    proptest! {
        #![proptest_config(ProptestConfig::with_cases(2_048))]

        /// `needed` is the share rounded up: never short of it, never more than
        /// one over it, never more than the whole, and never less for a higher
        /// threshold.
        #[test]
        fn needed_is_the_share_rounded_up(total in any::<u32>(), bps in 0u32..=10_000) {
            let n = needed(total, bps);
            let exact = total as u64 * bps as u64;
            prop_assert!(n as u64 * 10_000 >= exact, "needed({}, {}) = {} falls short", total, bps, n);
            prop_assert!(n <= total);
            if n > 0 {
                prop_assert!((n as u64 - 1) * 10_000 < exact, "needed({}, {}) = {} is more than rounding up", total, bps, n);
            }
            if bps < 10_000 {
                prop_assert!(needed(total, bps + 1) >= n);
            }
            prop_assert_eq!(n, share(total, bps));
        }
    }

    proptest! {
        #![proptest_config(ProptestConfig::with_cases(64))]

        /// What members spend alone stays inside the allowance, window by
        /// window, and a spend that is refused changes nothing at all.
        ///
        /// The model keeps the contract's own rule: a window opens at the first
        /// spend after the last one closed. That allows up to twice the limit in
        /// any span one window long that straddles two windows, and never more,
        /// which is checked too.
        #[test]
        fn the_spend_window_never_lets_out_more_than_the_limit(
            limit in 1i128..=1_000,
            width in 1u64..=DAY,
            steps in proptest::collection::vec((0u64..=2 * DAY, 1i128..=1_500), 1..30),
        ) {
            let f = setup(Policy { spend_limit: limit, spend_window: width, ..strict() });
            f.env.mock_all_auths();

            let mut now = START;
            // (start, spent) of the window the model has open, if any.
            let mut window: Option<(u64, i128)> = None;
            // Every spend that went through: when, and how much.
            let mut paid: std::vec::Vec<(u64, i128)> = std::vec::Vec::new();

            for (advance, wanted) in steps {
                // Advances are scaled to the window, so most steps stay inside
                // one and some cross into the next.
                now += advance % (2 * width + 1);
                f.env.ledger().set_timestamp(now);

                let open = match window {
                    Some((start, spent)) if now < start + width => (start, spent),
                    _ => (now, 0),
                };
                prop_assert_eq!(f.client.spendable(), limit - open.1);

                let before = (f.balance(&f.contract), f.balance(&f.payee));
                let result = f.client.try_spend(&f.ada, &f.token, &f.payee, &wanted);
                if open.1 + wanted <= limit {
                    prop_assert!(result.is_ok(), "{} refused with {} of {} left", wanted, limit - open.1, limit);
                    window = Some((open.0, open.1 + wanted));
                    paid.push((now, wanted));
                    prop_assert_eq!(f.balance(&f.contract), before.0 - wanted);
                    prop_assert_eq!(f.balance(&f.payee), before.1 + wanted);
                } else {
                    prop_assert_eq!(refused(result), Error::SpendLimitExceeded);
                    prop_assert_eq!(f.client.spendable(), limit - open.1, "a refused spend used the window");
                    prop_assert_eq!((f.balance(&f.contract), f.balance(&f.payee)), before);
                }
            }

            // Window by window, as the model opened them.
            let mut start: Option<u64> = None;
            let mut in_window = 0i128;
            for &(at, amount) in &paid {
                if start.is_none_or(|s| at >= s + width) {
                    start = Some(at);
                    in_window = 0;
                }
                in_window += amount;
                prop_assert!(in_window <= limit, "{} spent in one window with a limit of {}", in_window, limit);
            }
            // And in any span one window long, never more than two windows' worth.
            for &(from, _) in &paid {
                let span: i128 = paid.iter().filter(|(at, _)| *at >= from && *at < from + width).map(|(_, a)| a).sum();
                prop_assert!(span <= 2 * limit, "{} spent within {}s with a limit of {}", span, width, limit);
            }
        }
    }
}
