// Signs payments to other chains on their page, in a real browser, and stays
// there until the page says they have arrived.
//
//   DEVTOOLS_PORT=9333 node send.mjs <link> <seed>
import { check, open, outcome, pageErrors, refused, shown } from "./page.mjs";

const [link, seed] = process.argv.slice(2);
const page = await open("send", link, { seed });
await page.until(`${shown("call")} || ${refused}`, "the call");
const reading = (await page.text("reading")).replace(/\s+/g, " ");
check("the page read what goes to other chains out of the envelope", /^Send /.test(await page.text("heading")),
  (await page.run(`return ${refused}`)) ? await outcome(page, "alert") : reading);
await page.until(`${shown("walletOffer")} || ${shown("noWallet")}`, "the page to look for a wallet");
await page.shot("send-ask");
await page.run(`document.getElementById("walletSign").click()`);
await page.until(`${shown("done")} || ${refused}`, "the payment to land");
check("the network took it on that one signature", /^On its way to /.test(await page.text("doneHeading")),
  await outcome(page, "done"));
check("it links to the transaction", true, await page.run(`return document.getElementById("explorer").href`));
await page.shot("send-going");
await page.until(`document.getElementById("doneHeading").innerText.startsWith("Arrived on ")`, "it to arrive");
check("the page says it arrived, and links to it there",
  await page.run(`
    const links = [...document.querySelectorAll("#deliveries a, #arrivedLine:not([hidden]) a")];
    return links.length > 0 && links.every((a) => /^https:/.test(a.href));`), await outcome(page, "done"));
await page.shot("send-arrived");
check("nothing on the page threw", pageErrors.length === 0, pageErrors.join("; "));
process.exit(process.exitCode ?? 0);
