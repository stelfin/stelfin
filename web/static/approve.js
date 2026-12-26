(() => {
  "use strict";

  const $ = (id) => document.getElementById(id);

  // A disabled button whose label changed to "Sending…" says "working" to
  // anyone looking at it and nothing at all to a screen reader. aria-busy is
  // the part that is actually announced. Only for work in flight: a button
  // held closed by a gate is not busy, it is simply not available yet.
  const busy = (el, on) => {
    el.disabled = on;
    el.setAttribute("aria-busy", String(on));
  };


  function notice(title, detail, keepGoing) {
    const box = $("alert");
    box.innerHTML = "";
    const strong = document.createElement("strong");
    strong.textContent = title;
    box.appendChild(strong);
    // textContent, never innerHTML: some of this originates with a member's own
    // memo and must never be interpreted as markup.
    box.appendChild(document.createTextNode(detail));
    box.classList.toggle("progress", Boolean(keepGoing));
    // Severity decides the role. A partially-signed envelope is progress,
    // and announcing it assertively would teach signers to tune out the
    // assertive announcement, which is the same reason this page does not
    // colour it red. Focus moves only on a real refusal.
    box.setAttribute("role", keepGoing ? "status" : "alert");
    box.hidden = false;
    if (!keepGoing) {
      box.focus();
      $("proposal").hidden = true;
      $("done").hidden = true;
    }
  }

  const fail = (title, detail) => notice(title, detail, false);

  // The token lives in the fragment so it never reaches the server as part of a
  // URL, and so it stays out of access logs and Referer headers. Stripped from
  // the address bar immediately.
  const token = StelfinLink.token();

  if (!token) {
    fail("This link is incomplete.", "Open the link from your chat message again.");
    return;
  }

  const short = (s) => (s && s.length > 14 ? s.slice(0, 6) + "…" + s.slice(-6) : s || "");

  async function api(method, path, body) {
    const res = await fetch(path, {
      method,
      headers: {
        Authorization: "Bearer " + token,
        ...(body ? { "Content-Type": "application/json" } : {}),
      },
      body: body ? JSON.stringify(body) : undefined,
    });
    if (!res.ok) {
      const text = (await res.text()).trim();
      const err = new Error(text || res.statusText);
      err.status = res.status;
      throw err;
    }
    return res.json();
  }

  // explain names what went wrong. write is true for a request that signs or
  // submits: when its outcome is unknown, the page must not say nothing
  // happened. See outcome.js.
  function explain(err, write) {
    switch (err.status) {
      case 401:
        return ["This link has expired.", "Ask stelfin for a new one in your chat."];
      case 404:
        return ["This proposal no longer exists.", "Ask stelfin for the current one."];
      case 409:
        return [
          "This proposal is not ready, or no longer open.",
          "Reload to see where it stands — something changed since this page loaded.",
        ];
      case 400:
        return [
          "That signature is not for this proposal.",
          "Sign the envelope shown here, not a copy from an earlier message.",
        ];
      case 422:
        return [
          "The network refused this transaction.",
          "Ask stelfin in your chat: /execute there says what the network objected to, and whether the proposal is still open.",
        ];
      case 503:
        return ["Approvals are not available.", "This deployment has not enabled them."];
      default:
        return StelfinOutcome.fallback(err, {
          write,
          ask: "Ask stelfin in your chat: /proposals shows where it stands. Check there before trying again.",
        });
    }
  }

  // The check the whole page exists for.
  //
  // Derive the description from the envelope, render the canonical form, and
  // compare it to the server's byte for byte. Nothing below reads the server's
  // description for display, so a disagreement here means the two implement
  // different opinions about what this transaction does — and the correct
  // response to that is to sign nothing.
  function derive(data) {
    const d = StelfinDescribe.describeTx(data.xdr, data.network_passphrase);
    const ours = StelfinDescribe.canonical(d);
    if (ours !== data.canonical) {
      throw new Error(
        "stelfin's description of this transaction does not match what your " +
          "browser reads from it"
      );
    }
    if (d.hash !== data.hash) {
      throw new Error("the envelope is not the transaction this proposal names");
    }
    // The envelope spends from whoever its source is, and the page is about to
    // say which treasury this is. Those have to be the same account. Agreeing
    // with the server about what the envelope says does not establish it: the
    // server could describe, accurately, an envelope from some other account
    // this signer also signs for, under this treasury's name.
    if (d.source !== data.treasury) {
      throw new Error("the envelope is sent from a different account than the treasury this proposal names");
    }
    return d;
  }

  // What to call it, above the operations. Worked out by this page from the
  // envelope: see StelfinPolicy.kind.
  const HEADINGS = {
    payment: ["Approve a payment", "It pays out of the treasury."],
    batch: ["Approve a batch of payments", "It pays several people out of the treasury, in one transaction."],
    "trustline-open": [
      "Approve a new trustline",
      "It lets the treasury hold an asset it could not hold before, and locks 0.5 XLM of its reserve. It moves nothing.",
    ],
    "trustline-close": [
      "Approve closing a trustline",
      "Afterwards the treasury cannot be paid in that asset until a trustline is opened again. It moves nothing.",
    ],
    swap: [
      "Approve a swap",
      "The treasury pays itself: it sends exactly the amount below and receives at least the minimum, or the swap does not happen.",
    ],
    other: ["Approve this proposal", "Read each operation below: together they are what this does."],
  };

  // A batch is shown as one number and a list, because that is how it is read.
  //
  // The total is computed here from the operations. The server sends one too;
  // this page does not use it. A page that displayed the server's figure and
  // verified its own quietly would show the wrong number on exactly the day the
  // check was the part that broke.
  function renderBatch(d, data) {
    const box = $("batch");
    if (d.operations.length < 2) {
      box.hidden = true;
      return;
    }

    let summary;
    try {
      summary = StelfinPolicy.batch(d, { source: d.source });
    } catch (err) {
      // Not a batch by this page's rules — a mixed-asset envelope, or one with
      // something other than payments in it. Shown row by row instead, with no
      // total, because a total that does not describe everything present is
      // worse than none.
      $("batchNote").textContent =
        "No total is shown: " + err.message + ". Read every row below.";
      $("batchTotal").textContent = "—";
      $("batchRows").textContent = String(d.operations.length);
      box.hidden = false;
      return;
    }

    $("batchTotal").textContent = summary.total + " " + assetCode(summary.asset);
    $("batchRows").textContent = String(summary.rows);
    $("batchNote").textContent =
      "Your browser added this up from the " + summary.rows +
      " payments below. It is not a figure stelfin sent.";
    box.hidden = false;
    void data;
  }

  function assetCode(asset) {
    if (!asset || asset === "native") return "XLM";
    const at = asset.indexOf(":");
    return at === -1 ? asset : asset.slice(0, at);
  }

  // The anchor's terms for a bank payout. A response without them, such as the
  // one that follows signing, leaves what is already shown.
  function renderPayout(p) {
    if (!p) return;
    $("payoutAnchor").textContent = p.anchor;
    $("payoutReceives").textContent = p.receives || "not stated";
    $("payoutFee").textContent = p.fee || "not stated";
    $("payoutRate").textContent = p.rate || "not stated";
    $("payoutExpires").textContent =
      p.quote_expires_at ? new Date(p.quote_expires_at).toLocaleString() : "not stated";
    $("payoutReference").textContent = p.reference;
    $("payoutStated").textContent = p.stated || "";
    $("payoutStatedRow").hidden = !p.stated;
    $("payout").hidden = false;
  }

  function renderPeople(id, addresses, emptyText) {
    const list = $(id);
    list.innerHTML = "";
    if (!addresses || !addresses.length) {
      const li = document.createElement("li");
      li.className = "note";
      li.textContent = emptyText;
      list.appendChild(li);
      return;
    }
    for (const address of addresses) {
      const li = document.createElement("li");
      const code = document.createElement("code");
      code.textContent = address;
      li.appendChild(code);
      list.appendChild(li);
    }
  }

  // Every operation is drawn in its own box. A five-operation payroll must not
  // read as one payment with a long description.
  function renderOperations(d) {
    const box = $("operations");
    box.innerHTML = "";
    for (const op of d.operations) {
      const section = document.createElement("section");
      section.className = "op";

      const title = document.createElement("h3");
      const idx = document.createElement("span");
      idx.className = "idx";
      idx.textContent = "#" + (op.index + 1) + " ";
      title.appendChild(idx);
      title.appendChild(document.createTextNode(op.type));
      section.appendChild(title);

      // The one-line summary comes from the same local derivation as the
      // fields below it, so it cannot say something the fields contradict.
      if (op.summary) {
        const summary = document.createElement("p");
        summary.className = "note";
        summary.textContent = op.summary;
        section.appendChild(summary);
      }

      const dl = document.createElement("dl");
      for (const field of op.fields) {
        const row = document.createElement("div");
        row.className = "row";
        const dt = document.createElement("dt");
        dt.textContent = field.label;
        const dd = document.createElement("dd");
        let tree = null;
        if (op.type === "invoke_contract" && field.kind === "raw" && /^arg \d+$/.test(field.label)) {
          try {
            tree = StelfinScvalTree.parse(field.value);
          } catch (_) {
            tree = null;
          }
        }
        if (tree) {
          row.className = "row arg";
          dd.appendChild(StelfinScvalTree.renderDOM(tree, document));
          const details = document.createElement("details");
          details.className = "scv-exact";
          const sum = document.createElement("summary");
          sum.textContent = "exact form";
          const exact = document.createElement("code");
          exact.setAttribute("translate", "no");
          exact.textContent = field.value;
          details.appendChild(sum);
          details.appendChild(exact);
          dd.appendChild(details);
        } else {
          const code = document.createElement("code");
          code.textContent = field.kind === "address" ? short(field.value) : field.value;
          code.title = field.value;
          dd.appendChild(code);
        }
        row.appendChild(dt);
        row.appendChild(dd);
        dl.appendChild(row);
      }
      section.appendChild(dl);
      box.appendChild(section);
    }
  }

  // Which network this proposal is on, once the server has said. Kept for the
  // link to the transaction, which is made after the proposal has left the
  // screen.
  let passphrase = "";

  // xlm writes an amount of stroops as XLM, exactly and without the zeros
  // nobody reads: 100 is 0.00001, not 0.0000100.
  function xlm(stroops) {
    const text = StelfinPolicy.fromStroops(BigInt(stroops));
    return text.replace(/\.?0+$/, "");
  }

  // The proposal as last rendered, after its checks passed. The phone hand-off
  // reads its envelope and signer list from here, never from an unchecked
  // response.
  let shown = null;

  function render(data) {
    passphrase = data.network_passphrase;
    let d;
    try {
      d = derive(data);
    } catch (err) {
      fail("stelfin will not ask you to sign this.", err.message);
      return null;
    }

    const [heading, what] = HEADINGS[StelfinPolicy.kind(d)] || HEADINGS.other;
    $("heading").textContent = heading;
    $("lede").textContent =
      what + " Signing commits you to exactly what is shown below, which your browser " +
      "read from the envelope itself.";
    $("treasury").textContent =
      data.treasury_label ? data.treasury_label + " · " + data.treasury : data.treasury;
    $("weight").textContent = data.have + " of " + data.need;
    $("expires").textContent = new Date(data.expires_at).toLocaleString();
    // In XLM, which is what a fee is paid in and what anybody has heard of.
    // A stroop is a ten-millionth of one, and "100 stroops" on a screen where
    // somebody is checking an amount reads as a hundred of something.
    $("fee").textContent = xlm(d.fee) + " XLM";
    $("memo").textContent = d.memo_type === "none" ? "none" : d.memo_type + ": " + d.memo;
    $("sequence").textContent = d.sequence;

    renderPayout(data.payout);
    renderBatch(d, data);
    renderOperations(d);
    renderPeople("signed", data.signed, "Nobody yet.");
    renderPeople("missing", data.missing, "Nobody — it has every signature.");

    $("envelope").value = data.xdr;
    $("ready").hidden = !data.ready;
    $("proposal").hidden = false;
    shown = data;
    return d;
  }

  async function refresh(signedXDR) {
    try {
      const data = signedXDR
        ? await api("POST", "/v1/proposal/approve", { signed_xdr: signedXDR })
        : await api("GET", "/v1/proposal");
      $("alert").hidden = true;
      return render(data);
    } catch (err) {
      const [title, detail] = explain(err, Boolean(signedXDR));
      // A rejected signature leaves the proposal itself intact, so the page
      // stays usable and the next attempt can be pasted into the same box.
      notice(title, detail, err.status === 400 && !$("proposal").hidden);
      return null;
    }
  }

  // SEP-7: hand the envelope to a wallet app on a phone.
  //
  // Offered only once the page has rendered the proposal, which it does only
  // after its own checks on the envelope pass; the link is built here from that
  // checked envelope. The server is asked for one thing, a callback URL, which
  // carries a one-time capability rather than this page's token. The wallet
  // POSTs its signature there, and this page finds out by reading the proposal
  // again, the same way a reload would.
  const PHONE_POLL_MS = 4000;
  let phoneTimer = null;

  function stopPhone(message) {
    if (phoneTimer) clearInterval(phoneTimer);
    phoneTimer = null;
    $("phoneReady").hidden = true;
    if (message) {
      $("phoneStatus").textContent = message;
      $("phoneStatus").hidden = false;
    }
  }

  function offerPhone() {
    $("phoneOffer").hidden = false;
    $("phoneStart").addEventListener("click", async () => {
      if (!shown) return;
      stopPhone("");
      $("phoneStatus").hidden = true;
      busy($("phoneStart"), true);
      let link;
      try {
        link = await api("POST", "/v1/proposal/wallet-link");
      } catch (err) {
        const [title, detail] = explain(err);
        notice(title, detail, true);
        busy($("phoneStart"), false);
        return;
      }
      busy($("phoneStart"), false);

      const label = shown.treasury_label || short(shown.treasury);
      const uri = StelfinSep7.uri({
        xdr: shown.xdr,
        callback: link.callback_url,
        passphrase,
        msg: "stelfin: approve proposal #" + shown.id + " for " + label,
      });

      $("phoneOpen").onclick = () => {
        window.location.href = uri;
      };
      const m = StelfinSep7.matrix(uri);
      $("phoneQR").hidden = !m;
      $("phoneTooBig").hidden = Boolean(m);
      if (m) StelfinSep7.draw($("phoneQR"), m, 4);
      $("phoneReady").hidden = false;
      $("phoneStatus").textContent = "Waiting for the wallet to send your signature back…";
      $("phoneStatus").hidden = false;

      const before = (shown.signed || []).length;
      const expires = new Date(link.expires_at).getTime();
      phoneTimer = setInterval(async () => {
        if (Date.now() >= expires) {
          stopPhone("That phone link has expired. Press the button again for a new one.");
          return;
        }
        let data;
        try {
          data = await api("GET", "/v1/proposal");
        } catch (_) {
          return; // a dropped poll is retried on the next tick
        }
        if ((data.signed || []).length > before) {
          stopPhone("");
          if (render(data)) {
            $("phoneStatus").textContent = "Your wallet's signature was received and counted.";
            $("phoneStatus").hidden = false;
          }
        }
      }, PHONE_POLL_MS);
    });
  }

  (async () => {
    if (!(await refresh(null))) return;

    $("submit").addEventListener("click", async () => {
      const pasted = $("signed_xdr").value.trim();
      if (!pasted) {
        notice("Nothing to submit.", "Paste the signed envelope first.", true);
        return;
      }
      busy($("submit"), true);
      const ok = await refresh(pasted);
      if (ok) $("signed_xdr").value = "";
      busy($("submit"), false);
    });

    StelfinClipboard.wire($("copyEnvelope"), $("envelope"), $("copiedEnvelope"));

    // The same exchange as the box below, with the copying taken out of it:
    // the envelope this page has already derived and checked goes to the
    // wallet, and one signature comes back. Whoever is signing is one of the
    // treasury's signers and not the treasury, so no particular account is
    // asked for; whether the signature counts is decided by the account's own
    // signer list, as it is for a pasted one.
    StelfinWallet.offer({
      section: $("walletOffer"),
      button: $("walletSign"),
      absent: $("noWallet"),
      envelope: () => ({ xdr: $("envelope").value, passphrase }),
      signed: async ({ xdr }) => {
        await refresh(xdr);
      },
      refused: (title, detail) => notice(title, detail, true),
    }).then((there) => {
      if (there) $("pasteHeading").textContent = "Or sign in another wallet";
    });

    offerPhone();

    $("execute").addEventListener("click", async () => {
      busy($("execute"), true);
      try {
        const res = await api("POST", "/v1/proposal/execute");
        $("doneHeading").textContent = "Submitted to the network";
        $("doneLede").textContent =
          "Transaction " + res.hash + ", in ledger " + res.ledger +
          ". You can close this page and go back to your chat.";
        StelfinChain.point($("explorer"), passphrase, res.hash);
        $("alert").hidden = true;
        $("proposal").hidden = true;
        $("done").hidden = false;
      } catch (err) {
        const [title, detail] = explain(err, true);
        fail(title, detail);
      }
    });
  })();
})();
