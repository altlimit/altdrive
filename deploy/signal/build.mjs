#!/usr/bin/env node
// Regenerates deploy/signal/altengine.json with exact SHA-256 hashes for
// one-click "Deploy to AltEngine" and `altengine deploy`.
import { createHash } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
import { resolve, dirname } from "node:path";
import { fileURLToPath } from "node:url";

const here = dirname(fileURLToPath(import.meta.url));
const sha256 = (rel) => {
  const buf = readFileSync(resolve(here, rel));
  return {
    hash: createHash("sha256").update(buf).digest("hex"),
    size: buf.length,
  };
};

const fn = sha256("app/fns/signal.mjs");
const site = sha256("app/site/index.html");

const manifest = {
  altengine: 2,
  name: "altdrive-signal",
  title: "AltDrive NAT Signaling",
  version: "1.0.0",
  description:
    "Lightweight AltEngine Channel signaling function for AltDrive simultaneous QUIC UDP hole-punching across NATs. Zero file data passes through this function.",
  instances: {
    sig: {
      service: "channel",
    },
    fns: {
      service: "functions",
      env: {
        SIGNAL_CHANNEL: "${sig}",
      },
      config: {
        corsOrigins: ["${site:origin}"],
      },
      functions: {
        signal: {
          module: {
            url: "./app/fns/signal.mjs",
            sha256: fn.hash,
          },
          grants: {
            "channel:${sig}": "write",
          },
        },
      },
    },
    site: {
      service: "static",
      site: {
        base: "./app/site/",
        files: {
          "/index.html": {
            hash: site.hash,
            size: site.size,
          },
        },
      },
      runtimeConfig: {
        path: "/altengine.json",
        expose: ["fns"],
      },
    },
  },
};

writeFileSync(resolve(here, "altengine.json"), JSON.stringify(manifest, null, 2) + "\n");
console.log("Wrote deploy/signal/altengine.json", { signalSha256: fn.hash, indexSha256: site.hash });
