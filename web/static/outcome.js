// What a page may honestly say when a request to stelfin fails in a way it
// does not recognise.
//
// Three things can have happened, and they are not the same:
//
//   - the request never got an answer: fetch rejected, so there is no status.
//     The connection may have dropped before the request left, or after the
//     server acted on it and before the reply arrived. From here those look
//     identical.
//   - the server answered 5xx: it may have crashed after sending a
//     transaction, not before.
//   - the server answered a status the page knows: that page's own words apply,
//     and this module is not asked.
//
// For a read nothing can have changed, so "could not reach stelfin, reload" is
// the whole truth. For a write that submits or signs, the page does not know
// whether it went through, and must not say "nothing was sent" and "try again":
// that is how a payment goes out twice. It says the outcome is unknown and
// points to the chat, where stelfin can say where things stand.
(function (root, factory) {
  if (typeof module === "object" && module.exports) {
    module.exports = factory();
  } else {
    root.StelfinOutcome = factory();
  }
})(typeof self !== "undefined" ? self : this, function () {
  "use strict";

  const UNREACHED = "unreached";
  const SERVER = "server";
  const ANSWERED = "answered";

  // classify says which of the three an error is. An error with no numeric
  // status never got an answer: that is what a rejected fetch looks like, and
  // the pages only set a status from a response.
  function classify(err) {
    const status = err && err.status;
    if (typeof status !== "number" || !status) return UNREACHED;
    if (status >= 500) return SERVER;
    return ANSWERED;
  }

  const DEFAULT_ASK = "Ask stelfin in your chat where things stand before trying again.";

  // fallback returns [title, detail] for an error the page has no words of its
  // own for.
  //
  // write is true for a request that submits or signs something. ask, if
  // given, replaces the pointer to the chat for that page — /proposals for a
  // proposal, for example — and is only used for writes, where it is needed.
  function fallback(err, { write, ask } = {}) {
    const kind = classify(err);
    if (!write) {
      if (kind === UNREACHED) {
        return ["Could not reach stelfin.", "Check your connection and reload this page."];
      }
      return ["Something went wrong.", "Nothing was changed. Reload this page in a moment."];
    }

    const next = ask || DEFAULT_ASK;
    if (kind === UNREACHED) {
      return [
        "Could not reach stelfin.",
        "The connection dropped before stelfin answered, so this may or may not have gone through. " + next,
      ];
    }
    if (kind === SERVER) {
      return [
        "stelfin did not finish answering.",
        "It may have gone through anyway. " + next,
      ];
    }
    return ["Something went wrong.", "Nothing is known to have been sent. " + next];
  }

  return { classify, fallback, UNREACHED, SERVER, ANSWERED };
});
