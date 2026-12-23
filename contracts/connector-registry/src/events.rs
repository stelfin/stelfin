//! Registry changes indexed by connector.

use soroban_sdk::{contractevent, Address, Symbol};

#[contractevent]
#[derive(Clone, Debug, Eq, PartialEq)]
pub struct Granted {
    #[topic]
    pub connector: Symbol,
    pub not_before: u64,
    pub not_after: u64,
    pub per_call_limit: i128,
    pub daily_limit: i128,
}

#[contractevent]
#[derive(Clone, Debug, Eq, PartialEq)]
pub struct Revoked {
    #[topic]
    pub connector: Symbol,
    pub by: Address,
    pub reason: Symbol,
}

#[contractevent]
#[derive(Clone, Debug, Eq, PartialEq)]
pub struct Authorised {
    #[topic]
    pub connector: Symbol,
    pub amount: i128,
}
