import { setDefaultAutoSelectFamilyAttemptTimeout } from "node:net";
import { createBridge } from "./bridge.mjs";
import { TESTNET } from "./networks.mjs";
import { serve } from "./server.mjs";

// Node gives up on each of a server's addresses after a quarter of a second,
// which on a slow connection is every one of them.
setDefaultAutoSelectFamilyAttemptTimeout(3000);

const [host, port] = (process.env.HELPER_ADDR ?? "127.0.0.1:8090").split(/:(?=\d+$)/);
const server = serve(createBridge({ net: TESTNET }));
server.listen(Number(port), host, () => console.log(`crosschain helper on ${host}:${port}, testnet`));
for (const signal of ["SIGINT", "SIGTERM"]) process.on(signal, () => server.close(() => process.exit(0)));
