import { SITE } from "@/lib/data/site";

// What was sent to the network, and what the network did with it.
//
// Copied from the records the live runs write, docs/evidence/guarded-treasury.json
// and docs/evidence/crosschain-treasury.json, in plainer words. A new run makes
// new transactions, so a new record means changing the hashes here with it.
// Nothing belongs in this file that is not a transaction somebody can open.

const TX = "https://stellar.expert/explorer/testnet/tx/";

export interface Attempt {
  what: string;
  outcome: "paid" | "refused";
  tx: string;
}

export const ATTEMPTS: Attempt[] = [
  {
    what: "One member pays somebody on the list",
    outcome: "paid",
    tx: "664d195bed5038492e1c6b74364ac66f9ad036ff2497b32a597cd4ae5b21f1b1",
  },
  {
    what: "Our own server tries to pay itself",
    outcome: "refused",
    tx: "88ae7434879878d9afbc6a34a55c079f153b3196028ac1e3efe923a53f27f94c",
  },
  {
    what: "Our server says a member signed, and they did not",
    outcome: "refused",
    tx: "6db8ab23e1a25ef071326539c7fe43689994a80016c761a76d96570d0828655b",
  },
  {
    what: "One member pays a stranger",
    outcome: "refused",
    tx: "97efbb9e84cb5513dc2ca58795cb094b1530b357f6ab0f60212e316cdb339db3",
  },
  {
    what: "One member goes over the day's limit",
    outcome: "refused",
    tx: "ebb536e1bc451bb1746fe00a6f51d2771824b0e146513d6bc57b0f20a91ac637",
  },
  {
    what: "One member tries to remove the rules",
    outcome: "refused",
    tx: "075830b700514bd9e75e88549d2a1c3a8a20ae95249d8e7f19de5b9dc900fa60",
  },
  {
    what: "Two members pay the stranger together",
    outcome: "paid",
    tx: "3a132ab0ead4d12c00d89778a8d6b68ddaecbc242b79affe4aea60ce8777428c",
  },
];

/** One payment to five addresses on five networks, on one signature. */
export const FIVE_NETWORKS_TX = "13d80cdfdfa8768f74e8f413fbcf356e4efbbc12383477d0b33db635f16f1a86";

export const txUrl = (hash: string) => TX + hash;

export const EVIDENCE_URL = `${SITE.githubUrl}#a-group-treasury-its-own-bot-cannot-break`;
