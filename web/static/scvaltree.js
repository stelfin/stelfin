// Parse the canonical Soroban argument text into a readable tree, or refuse.
//
// Reads the exact string describeInvoke() already put into the canonical
// description — never the XDR again — so nothing can appear in the tree that
// was not covered by the byte-for-byte comparison with the server. Every
// escape rule in scval.js is reversed bijectively; anything ambiguous,
// out-of-range, or malformed is refused so the caller falls back to the raw
// canonical string alone.
(function (root, factory) {
  if (typeof module === "object" && module.exports) {
    module.exports = factory();
  } else {
    root.StelfinScvalTree = factory();
  }
})(typeof self !== "undefined" ? self : this, function () {
  "use strict";

  function Refused(message) {
    this.name = "Refused";
    this.message = message;
  }
  Refused.prototype = Object.create(Error.prototype);

  const DELIMITERS = ",[]{}=";
  const MAX_DEPTH = 64;
  const BASE32 = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567";

  const INT_BOUNDS = {
    u32: [0n, (1n << 32n) - 1n],
    i32: [-(1n << 31n), (1n << 31n) - 1n],
    u64: [0n, (1n << 64n) - 1n],
    i64: [-(1n << 63n), (1n << 63n) - 1n],
    timepoint: [0n, (1n << 64n) - 1n],
    duration: [0n, (1n << 64n) - 1n],
    u128: [0n, (1n << 128n) - 1n],
    i128: [-(1n << 127n), (1n << 127n) - 1n],
    u256: [0n, (1n << 256n) - 1n],
    i256: [-(1n << 255n), (1n << 255n) - 1n],
  };

  function typeLabel(type) {
    switch (type) {
      case "u32":
      case "i32":
      case "u64":
      case "i64":
      case "u128":
      case "i128":
      case "u256":
      case "i256":
        return "whole number (" + type + ")";
      case "timepoint":
        return "timestamp (timepoint)";
      case "duration":
        return "duration (duration)";
      case "addr":
        return "address";
      case "str":
        return "text";
      case "sym":
        return "symbol";
      case "bytes":
        return "bytes";
      case "bool":
        return "boolean";
      case "void":
        return "void";
      case "vec":
        return "list";
      case "map":
        return "map";
      default:
        throw new Refused("unknown Soroban value tag: " + type);
    }
  }

  function groupDigits(decimal) {
    if (decimal[0] === "-") {
      return "-" + decimal.slice(1).replace(/\B(?=(\d{3})+(?!\d))/g, ",");
    }
    return decimal.replace(/\B(?=(\d{3})+(?!\d))/g, ",");
  }

  function crc16XModem(bytes, len) {
    let crc = 0x0000;
    for (let i = 0; i < len; i++) {
      crc ^= bytes[i] << 8;
      for (let bit = 0; bit < 8; bit++) {
        crc = crc & 0x8000 ? ((crc << 1) ^ 0x1021) & 0xffff : (crc << 1) & 0xffff;
      }
    }
    return crc;
  }

  function isValidAddress(str) {
    if (typeof str !== "string" || str.length !== 56 || !/^[GC][A-Z2-7]{55}$/.test(str)) {
      return false;
    }
    const bytes = new Uint8Array(35);
    let buffer = 0;
    let bits = 0;
    let idx = 0;
    for (let i = 0; i < 56; i++) {
      const val = BASE32.indexOf(str[i]);
      if (val === -1) return false;
      buffer = (buffer << 5) | val;
      bits += 5;
      if (bits >= 8) {
        bits -= 8;
        bytes[idx++] = (buffer >> bits) & 0xff;
      }
    }
    const expectedVersion = str[0] === "G" ? 6 << 3 : 2 << 3;
    if (bytes[0] !== expectedVersion) return false;
    const expectedCrc = crc16XModem(bytes, 33);
    const actualCrc = bytes[33] | (bytes[34] << 8);
    return expectedCrc === actualCrc;
  }

  function escape(value) {
    let out = "";
    for (const ch of String(value)) {
      const code = ch.codePointAt(0);
      if (ch === "\\") out += "\\\\";
      else if (ch === "\n") out += "\\n";
      else if (ch === "\r") out += "\\r";
      else if (ch === "\t") out += "\\t";
      else if (code < 0x20 || DELIMITERS.includes(ch)) {
        out += "\\u" + code.toString(16).padStart(4, "0");
      } else out += ch;
    }
    return out;
  }

  function unescape(raw) {
    let out = "";
    for (let i = 0; i < raw.length; ) {
      const ch = raw[i];
      const code = raw.charCodeAt(i);
      if (ch !== "\\") {
        if (code < 0x20 || DELIMITERS.includes(ch)) {
          throw new Refused("unescaped control character or delimiter");
        }
        out += ch;
        i++;
        continue;
      }
      if (i + 1 >= raw.length) throw new Refused("dangling escape backslash");
      const next = raw[i + 1];
      if (next === "\\") { out += "\\"; i += 2; }
      else if (next === "n") { out += "\n"; i += 2; }
      else if (next === "r") { out += "\r"; i += 2; }
      else if (next === "t") { out += "\t"; i += 2; }
      else if (next === "u") {
        if (i + 6 > raw.length) throw new Refused("truncated unicode escape");
        const hex = raw.slice(i + 2, i + 6);
        if (!/^[0-9a-f]{4}$/.test(hex)) throw new Refused("invalid unicode escape");
        const uCode = parseInt(hex, 16);
        const uCh = String.fromCharCode(uCode);
        const canonicalU =
          (uCode < 0x20 && uCode !== 0x09 && uCode !== 0x0a && uCode !== 0x0d) ||
          DELIMITERS.includes(uCh);
        if (!canonicalU) throw new Refused("non-canonical unicode escape");
        out += uCh;
        i += 6;
      } else {
        throw new Refused("unknown escape sequence");
      }
    }
    if (typeof out.isWellFormed === "function" && !out.isWellFormed()) {
      throw new Refused("malformed surrogate in text");
    }
    return out;
  }

  function parseScalar(type, raw) {
    const label = typeLabel(type);
    if (Object.prototype.hasOwnProperty.call(INT_BOUNDS, type)) {
      const [min, max] = INT_BOUNDS[type];
      const ok = min === 0n ? /^(0|[1-9][0-9]*)$/.test(raw) : /^(0|-?[1-9][0-9]*)$/.test(raw);
      if (!ok) throw new Refused("invalid integer literal for " + type);
      const n = BigInt(raw);
      if (n < min || n > max) throw new Refused(type + " value out of range");
      return { type, label, value: raw, display: groupDigits(raw) };
    }
    switch (type) {
      case "void":
        if (raw !== "") throw new Refused("void carries no payload");
        return { type, label, value: "", display: "none" };
      case "bool":
        if (raw !== "true" && raw !== "false") throw new Refused("invalid boolean");
        return { type, label, value: raw === "true", display: raw };
      case "addr":
        if (!isValidAddress(raw)) throw new Refused("invalid Stellar address");
        return { type, label, value: raw, display: raw };
      case "bytes":
        if (!/^([0-9a-f]{2})*$/.test(raw)) throw new Refused("invalid hex bytes");
        return { type, label, value: raw, display: raw };
      case "sym":
      case "str": {
        const decoded = unescape(raw);
        return { type, label, value: decoded, display: decoded };
      }
      default:
        throw new Refused("unknown scalar tag: " + type);
    }
  }

  function parseAt(text, at, depth) {
    if (depth > MAX_DEPTH) throw new Refused("value nesting exceeds limit");
    const colon = text.indexOf(":", at);
    if (colon === -1) throw new Refused("missing type tag");
    const type = text.slice(at, colon);
    if (!/^[a-z0-9]+$/.test(type)) throw new Refused("invalid type tag");
    let i = colon + 1;

    if (type === "vec") {
      if (text[i] !== "[") throw new Refused("expected [ after vec:");
      i++;
      const items = [];
      if (i >= text.length) throw new Refused("unterminated vec");
      while (text[i] !== "]") {
        if (items.length > 0) {
          if (text[i] !== ",") throw new Refused("expected , between list items");
          i++;
        }
        const item = parseAt(text, i, depth + 1);
        items.push(item.node);
        i = item.end;
        if (i >= text.length) throw new Refused("unterminated vec");
      }
      return { node: { type: "vec", label: typeLabel("vec"), items }, end: i + 1 };
    }

    if (type === "map") {
      if (text[i] !== "{") throw new Refused("expected { after map:");
      i++;
      const entries = [];
      if (i >= text.length) throw new Refused("unterminated map");
      while (text[i] !== "}") {
        if (entries.length > 0) {
          if (text[i] !== ",") throw new Refused("expected , between map entries");
          i++;
        }
        const key = parseAt(text, i, depth + 1);
        if (text[key.end] !== "=") throw new Refused("expected = after map key");
        const val = parseAt(text, key.end + 1, depth + 1);
        entries.push({ key: key.node, value: val.node });
        i = val.end;
        if (i >= text.length) throw new Refused("unterminated map");
      }
      return { node: { type: "map", label: typeLabel("map"), entries }, end: i + 1 };
    }

    let end = i;
    while (end < text.length && !DELIMITERS.includes(text[end])) end++;
    return { node: parseScalar(type, text.slice(i, end)), end };
  }

  function parse(text) {
    if (typeof text !== "string" || text.length === 0) {
      throw new Refused("argument text must be a non-empty string");
    }
    const res = parseAt(text, 0, 0);
    if (res.end !== text.length) {
      throw new Refused("unexpected trailing characters in argument");
    }
    return res.node;
  }

  function serialize(node) {
    if (!node || typeof node !== "object" || typeof node.type !== "string") {
      throw new Refused("cannot serialize invalid tree node");
    }
    if (node.type === "vec") {
      if (!Array.isArray(node.items)) throw new Refused("vec node requires items");
      return "vec:[" + node.items.map(serialize).join(",") + "]";
    }
    if (node.type === "map") {
      if (!Array.isArray(node.entries)) throw new Refused("map node requires entries");
      return (
        "map:{" +
        node.entries.map((e) => serialize(e.key) + "=" + serialize(e.value)).join(",") +
        "}"
      );
    }
    if (node.type === "void") return "void:";
    if (node.type === "bool") {
      if (typeof node.value !== "boolean") throw new Refused("bool node requires boolean");
      return "bool:" + (node.value ? "true" : "false");
    }
    if (node.type === "sym" || node.type === "str") {
      if (typeof node.value !== "string") throw new Refused("text node requires string");
      return node.type + ":" + escape(node.value);
    }
    const check = parseScalar(node.type, String(node.value));
    return check.type + ":" + check.value;
  }

  function renderDOM(node, doc) {
    const d = doc || document;
    const box = d.createElement("div");
    box.className = "scv-node";

    const badge = d.createElement("span");
    badge.className = "scv-type";

    if (node.type === "vec") {
      badge.textContent = node.items.length === 0 ? "empty list" : "list (" + node.items.length + ")";
      box.appendChild(badge);
      if (node.items.length > 0) {
        const ol = d.createElement("ol");
        ol.className = "scv-list";
        for (const item of node.items) {
          const li = d.createElement("li");
          li.appendChild(renderDOM(item, d));
          ol.appendChild(li);
        }
        box.appendChild(ol);
      }
      return box;
    }

    if (node.type === "map") {
      badge.textContent = node.entries.length === 0 ? "empty map" : "map (" + node.entries.length + ")";
      box.appendChild(badge);
      if (node.entries.length > 0) {
        const ul = d.createElement("ul");
        ul.className = "scv-list scv-map";
        for (const entry of node.entries) {
          const li = d.createElement("li");
          li.className = "scv-entry";
          const k = d.createElement("div");
          k.className = "scv-key";
          k.appendChild(renderDOM(entry.key, d));
          const v = d.createElement("div");
          v.className = "scv-mapped";
          v.appendChild(renderDOM(entry.value, d));
          li.appendChild(k);
          li.appendChild(v);
          ul.appendChild(li);
        }
        box.appendChild(ul);
      }
      return box;
    }

    badge.textContent = node.label;
    box.appendChild(badge);
    if (node.type === "void") return box;

    if ((node.type === "str" || node.type === "sym" || node.type === "bytes") && node.value === "") {
      const empty = d.createElement("span");
      empty.className = "scv-empty";
      empty.textContent = node.type === "bytes" ? "0 bytes" : "empty";
      box.appendChild(empty);
      return box;
    }

    const code = d.createElement("code");
    code.className = "scv-val";
    code.setAttribute("translate", "no");
    code.textContent = node.display;
    box.appendChild(code);
    return box;
  }

  return { parse, serialize, renderDOM, groupDigits, typeLabel, escape, unescape, Refused };
});
