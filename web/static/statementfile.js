// Reads what a statement file covers, for the page to say before it is saved.
//
// The server writes the file and names it; this reads both back. It decides
// nothing: a file it cannot read is still the file, and the page offers it
// with less said about it.
(function (root, factory) {
  if (typeof module === "object" && module.exports) {
    module.exports = factory();
  } else {
    root.StelfinStatement = factory();
  }
})(typeof self !== "undefined" ? self : this, function () {
  "use strict";

  // filename reads the name out of a Content-Disposition header, or returns
  // the fallback. Only the plain quoted form is read, which is the only one
  // the server writes, and anything that could be a path is refused.
  function filename(header, fallback) {
    const m = /filename="([^"]+)"/.exec(String(header || ""));
    if (!m || /[\\/]/.test(m[1]) || !/\.csv$/.test(m[1])) return fallback;
    return m[1];
  }

  // rows splits CSV text into rows of fields, as RFC 4180 writes them:
  // quoted fields may hold commas, doubled quotes and line breaks.
  function rows(text) {
    const out = [];
    let row = [];
    let field = "";
    let quoted = false;
    for (let i = 0; i < text.length; i++) {
      const c = text[i];
      if (quoted) {
        if (c === '"' && text[i + 1] === '"') {
          field += '"';
          i++;
        } else if (c === '"') {
          quoted = false;
        } else {
          field += c;
        }
      } else if (c === '"') {
        quoted = true;
      } else if (c === ",") {
        row.push(field);
        field = "";
      } else if (c === "\n" || c === "\r") {
        if (c === "\r" && text[i + 1] === "\n") i++;
        row.push(field);
        out.push(row);
        row = [];
        field = "";
      } else {
        field += c;
      }
    }
    if (field !== "" || row.length) {
      row.push(field);
      out.push(row);
    }
    return out;
  }

  // summary counts the movements in a statement and names its assets. The
  // opening and closing balance rows are the frame around the movements, not
  // movements.
  function summary(text) {
    const all = rows(String(text || ""));
    const header = all.shift() || [];
    const what = header.indexOf("what");
    const asset = header.indexOf("asset");
    if (what === -1 || asset === -1) return null;
    let movements = 0;
    const assets = [];
    for (const r of all) {
      const kind = r[what];
      if (kind === "opening balance") {
        if (!assets.includes(r[asset])) assets.push(r[asset]);
      } else if (kind !== "closing balance" && kind !== undefined) {
        movements++;
      }
    }
    return { movements, assets };
  }

  return { filename, rows, summary };
});
