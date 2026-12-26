// Where a payment can go, per network. Testnet only, as stelfin's
// treasuries that can pay other chains are. The names and Circle's numbers for the
// chains are the SDK's.
//
// The bridge is Xebra's mainnet wrapper code, deployed on testnet. stelfin
// does not take its address from here: it reads the one the treasury's own
// rule is bound to.

import { EVM_CHAINS } from "@xebra/sdk/core";

// Circle's contracts, at the same address on every EVM testnet.
// https://developers.circle.com/cctp/references/contract-addresses
const CIRCLE = {
  "0x8fe6b999dc680ccfdd5bf7eb0974218be2542daa": "Circle's TokenMessenger",
  "0xe737e5cebeeba77efe34d4aa090756590b1ce275": "Circle's MessageTransmitter",
  "0xb43db544e2c27092c107639ad201b3defabcf192": "Circle's TokenMinter",
};

const chain = (id, usdc, explorer) => ({
  id,
  name: EVM_CHAINS[id].name,
  domain: EVM_CHAINS[id].cctpDomainId,
  // The SDK's ceilings on Circle's fee are for mainnet, and testnet's fees go
  // past them for no reason. The bridge's own cap applies either way.
  ceilingUnits: null,
  explorer,
  // Money minted to one of these cannot be got back.
  unsafe: { [usdc.toLowerCase()]: "the USDC contract", ...CIRCLE },
});

export const TESTNET = {
  passphrase: "Test SDF Network ; September 2015",
  rpc: "https://soroban-testnet.stellar.org",
  iris: "https://iris-api-sandbox.circle.com",
  bridge: "CBKBCGWRTE2LGLSJZV33GVAX5GI3ESSZLUCIZL2UTPCTWFIERJIXIFFG",
  chains: [
    chain("base", "0x036CbD53842c5426634e7929541eC2318f3dCF7e", "https://sepolia.basescan.org"),
    chain("arc", "0x3600000000000000000000000000000000000000", "https://testnet.arcscan.app"),
    chain("avalanche", "0x5425890298aed601595a70AB815c96711a31Bc65", "https://testnet.snowtrace.io"),
    {
      ...chain("optimism", "0x5fd84259d66Cd46123540766Be93DFE6D43130D7", "https://sepolia-optimism.etherscan.io"),
      name: "Optimism",
    },
    chain("polygon", "0x41E94Eb019C0762f9Bfcf9Fb1E58725BfB0e7582", "https://amoy.polygonscan.com"),
  ],
};
