(() => {
  "use strict";

  const $ = (id) => document.getElementById(id);

  function fail(title, detail) {
    const box = $("alert");
    box.innerHTML = "";
    const strong = document.createElement("strong");
    strong.textContent = title;
    box.appendChild(strong);
    box.appendChild(document.createTextNode(detail));
    box.setAttribute("role", "alert");
    box.hidden = false;
    $("loading").hidden = true;
    $("ready").hidden = true;
    box.focus();
  }

  // What each refusal means to the person holding the link, and what they can
  // do about it. Said in their terms, never the server's.
  const REFUSALS = {
    400: ["This period cannot be a statement.", "Ask again with /statement for a period of one day to a year."],
    401: ["This link has expired.", "Statement links last a few minutes. Ask for a new one with /statement."],
    403: ["This statement is no longer available.", "Only an admin can have it, and whoever asked for it is no longer one."],
    404: ["This statement is not available.", "The treasury may have been removed from the workspace. Ask again with /statement."],
    409: ["stelfin's books do not follow this treasury.", "Its address is booked as somebody's own wallet, so a statement of it would be theirs."],
    422: ["Too many movements for one statement.", "Ask again with /statement for a shorter period."],
  };

  const token = StelfinLink.token();
  if (!token) {
    fail("This link is incomplete.", "Open the link from your chat message again.");
    return;
  }

  let file = null;
  let name = "stelfin-statement.csv";

  async function load() {
    let res;
    try {
      res = await fetch("/v1/statement", { headers: { Authorization: "Bearer " + token } });
    } catch (_) {
      fail("Could not reach stelfin.", "Check your connection and reload this page.");
      return;
    }
    if (!res.ok) {
      const [title, detail] = REFUSALS[res.status] ||
        ["Something went wrong reading the statement.", "Try again in a moment, or ask for a new link with /statement."];
      fail(title, detail);
      return;
    }

    const text = await res.text();
    name = StelfinStatement.filename(res.headers.get("Content-Disposition"), name);
    file = new Blob([text], { type: "text/csv;charset=utf-8" });

    $("file").textContent = name;
    const summary = StelfinStatement.summary(text);
    if (summary) {
      $("movements").textContent = String(summary.movements);
      $("movementsRow").hidden = false;
      if (summary.assets.length) {
        $("assets").textContent = summary.assets.join(", ");
        $("assetsRow").hidden = false;
      }
    }
    $("loading").hidden = true;
    $("ready").hidden = false;
  }

  // Saved from what was already fetched, so the button works for as long as
  // the page is open, after the link itself has expired.
  $("download").addEventListener("click", () => {
    if (!file) return;
    const url = URL.createObjectURL(file);
    const a = document.createElement("a");
    a.href = url;
    a.download = name;
    document.body.appendChild(a);
    a.click();
    a.remove();
    setTimeout(() => URL.revokeObjectURL(url), 60000);
    const saved = $("saved");
    saved.textContent = "Saved as " + name + ".";
    saved.hidden = false;
  });

  load();
})();
