// Parse a Soroban contract's spec (contractspecv0 custom section) from its WASM,
// and use it to name a contract call's arguments.
//
// A Soroban SDK contract embeds its interface in a `contractspecv0` custom
// section of the built WASM: function names, and for each function, the name
// and type of every argument. When a call page knows that spec for the exact
// WASM hash a call is pinned to, each argument can be shown as
// "name: type = value" instead of just "value".
//
// Naming an argument is not interpreting it. The page still says what it says
// today: that a third-party call is shown value by value, and not understood.
//
// The XDR is decoded by the vendored stellar-sdk, which the pages already load,
// rather than by a second decoder here. Anything that does not decode to the end
// yields an empty result and the caller shows today's rendering: a wrong name
// shown to a signer would be worse than no name at all.

(function (root, factory) {
  if (typeof module === "object" && module.exports) {
    module.exports = factory(require("./stellar-sdk.min.js"));
  } else {
    root.StelfinContractSpec = factory(root.StellarSdk);
  }
})(typeof self !== "undefined" ? self : this, function (StellarSdk) {
  "use strict";

  // Find the `contractspecv0` custom section in a WASM module.
  //
  // A WASM file starts with an 8-byte magic and version header, then a
  // sequence of sections. Each section is a 1-byte id, a LEB128 length, and
  // that many bytes of content. A custom section (id 0) starts with a
  // LEB128-encoded name length, the name bytes, then arbitrary content.
  // The Soroban SDK names its spec section "contractspecv0".
  function findContractSpecSection(wasmBytes) {
    if (!wasmBytes || wasmBytes.length < 8) return null;
    const b = wasmBytes instanceof Uint8Array ? wasmBytes : new Uint8Array(wasmBytes);
    // Magic: 0asm 0x01 (version 1).
    if (b[0] !== 0x00 || b[1] !== 0x61 || b[2] !== 0x73 || b[3] !== 0x6d) return null;

    let pos = 8;
    while (pos < b.length) {
      const sectionId = b[pos];
      pos += 1;
      // LEB128 length
      let len = 0;
      let shift = 0;
      while (pos < b.length) {
        const byte = b[pos];
        pos += 1;
        len |= (byte & 0x7f) << shift;
        shift += 7;
        if ((byte & 0x80) === 0) break;
      }
      const contentStart = pos;
      const contentEnd = pos + len;
      if (contentEnd > b.length) return null;
      if (sectionId === 0) {
        // Custom section: name is LEB128 length + bytes.
        let nameLen = 0;
        let nShift = 0;
        let nPos = contentStart;
        while (nPos < b.length) {
          const byte = b[nPos];
          nPos += 1;
          nameLen |= (byte & 0x7f) << nShift;
          nShift += 7;
          if ((byte & 0x80) === 0) break;
        }
        const name = new TextDecoder("utf-8", { fatal: false }).decode(
          b.subarray(nPos, nPos + nameLen)
        );
        if (name === "contractspecv0") {
          return b.subarray(nPos + nameLen, contentEnd);
        }
      }
      pos = contentEnd;
    }
    return null;
  }

  // typeName renders one SCSpecTypeDef. It throws on a kind it does not know.
  function typeName(type) {
    const kind = type.switch().name.replace(/^scSpecType/, "");
    switch (kind) {
      case "Option":
        return typeName(type.option().valueType()) + "?";
      case "Result":
        return "result<" + typeName(type.result().okType()) + ", " + typeName(type.result().errorType()) + ">";
      case "Vec":
        return "vec<" + typeName(type.vec().elementType()) + ">";
      case "Map":
        return "map<" + typeName(type.map().keyType()) + ", " + typeName(type.map().valueType()) + ">";
      case "Tuple":
        return "(" + type.tuple().valueTypes().map(typeName).join(", ") + ")";
      case "BytesN":
        return "bytes<" + type.bytesN().n() + ">";
      case "Udt":
        return type.udt().name().toString();
      case "MuxedAddress":
        return "muxed_address";
      default:
        if (!/^(Val|Bool|Void|Error|U32|I32|U64|I64|Timepoint|Duration|U128|I128|U256|I256|Bytes|String|Symbol|Address)$/.test(kind)) {
          throw new Error("unknown spec type " + kind);
        }
        return kind.toLowerCase();
    }
  }

  // parseSpec turns the bytes of a `contractspecv0` section, a stream of
  // SCSpecEntry, into a map: { functionName: [{ name, type }, ...] }. Entries
  // that are not functions (structs, enums, errors, events) are decoded and
  // passed over.
  //
  // Returns an empty map when anything at all is off.
  function parseSpec(sectionBytes) {
    if (!sectionBytes || sectionBytes.length === 0) return {};
    try {
      // Spec takes base64, which needs no Buffer in the browser.
      let binary = "";
      for (const byte of sectionBytes) binary += String.fromCharCode(byte);
      const functions = [];
      for (const entry of new StellarSdk.contract.Spec(btoa(binary)).entries) {
        if (entry.switch().name !== "scSpecEntryFunctionV0") continue;
        const fn = entry.functionV0();
        functions.push([
          fn.name().toString(),
          fn.inputs().map((input) => ({ name: input.name().toString(), type: typeName(input.type()) })),
        ]);
      }
      return Object.fromEntries(functions);
    } catch {
      return {};
    }
  }

  // parseWasm finds the contractspecv0 section in WASM bytes and parses it.
  // Returns the same map as parseSpec, and the same empty map on failure.
  function parseWasm(wasmBytes) {
    const section = findContractSpecSection(wasmBytes);
    if (!section) return {};
    return parseSpec(section);
  }

  return {
    parseWasm,
    parseSpec,
    findContractSpecSection,
  };
});