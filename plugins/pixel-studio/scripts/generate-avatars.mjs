#!/usr/bin/env node
/**
 * Generate 64×64 pixel sprites with Gemini and replace only the marked
 * BUILTIN_PIXEL_AVATARS object in ui/main.js. This is a maintainer tool;
 * sharp is needed on the development machine, never inside the plugin bundle.
 */
import { createRequire } from "node:module";
import { readFile, rename, writeFile } from "node:fs/promises";
import { dirname, extname, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const require = createRequire(import.meta.url);
const scriptDir = dirname(fileURLToPath(import.meta.url));
const defaultEntry = resolve(scriptDir, "../ui/main.js");
const avatarPattern = /(\/\* __BUILTIN_PIXEL_AVATARS_START__ \*\/\s*const BUILTIN_PIXEL_AVATARS = )([\s\S]*?)(;\s*\/\* __BUILTIN_PIXEL_AVATARS_END__ \*\/)/;

function usage() {
  console.log(`Usage:
  node scripts/generate-avatars.mjs --agents agents.json [options]

Required:
  --agents <path>       JSON array (or {"agents": [...]}) containing
                        { id, name, avatar_url } and optional avatar_path.

Options:
  --entry <path>        Plugin entry to update (default: ui/main.js).
  --model <name>        Gemini image model (default: gemini-2.5-flash-image).
  --asset-base <url>    Base URL for relative avatar_url values.
  --only <id,id>        Generate only these Agent IDs.
  --force              Regenerate sprites already present in the entry.
  --timeout-ms <ms>     Per-request timeout (default: 120000).
  -h, --help           Show this help.

Environment:
  GEMINI_API_KEY        Required when at least one sprite needs generation.

The input accepts data:image URLs, HTTPS image URLs, local avatar_path files,
and emoji:<character> avatars. Existing sprites are preserved unless --force
is set. The script writes after each successful sprite so a later API failure
does not discard earlier work.`);
}

function parseArgs(argv) {
  const options = {
    entry: defaultEntry,
    model: "gemini-2.5-flash-image",
    force: false,
    timeoutMs: 120000,
  };
  for (let index = 0; index < argv.length; index += 1) {
    const argument = argv[index];
    if (argument === "--help" || argument === "-h") {
      options.help = true;
      continue;
    }
    if (argument === "--force") {
      options.force = true;
      continue;
    }
    const value = argv[index + 1];
    if (!value || value.startsWith("--")) throw new Error(`${argument} requires a value`);
    index += 1;
    if (argument === "--agents") options.agents = resolve(value);
    else if (argument === "--entry") options.entry = resolve(value);
    else if (argument === "--model") options.model = value;
    else if (argument === "--asset-base") options.assetBase = value;
    else if (argument === "--only") options.only = new Set(value.split(",").map((id) => id.trim()).filter(Boolean));
    else if (argument === "--timeout-ms") {
      options.timeoutMs = Number(value);
      if (!Number.isFinite(options.timeoutMs) || options.timeoutMs <= 0) {
        throw new Error("--timeout-ms must be a positive number");
      }
    } else throw new Error(`Unknown argument: ${argument}`);
  }
  return options;
}

async function readJson(path) {
  return JSON.parse(await readFile(path, "utf8"));
}

function extractBuiltin(entrySource) {
  const match = entrySource.match(avatarPattern);
  if (!match) throw new Error("Could not find the exact BUILTIN_PIXEL_AVATARS marker block");
  const builtin = JSON.parse(match[2]);
  if (!builtin || typeof builtin !== "object" || Array.isArray(builtin)) {
    throw new Error("BUILTIN_PIXEL_AVATARS must be a JSON object");
  }
  return { match, builtin };
}

function mimeType(path) {
  const extension = extname(path).toLowerCase();
  if (extension === ".jpg" || extension === ".jpeg") return "image/jpeg";
  if (extension === ".webp") return "image/webp";
  if (extension === ".gif") return "image/gif";
  return "image/png";
}

async function fetchWithTimeout(url, options, timeoutMs) {
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), timeoutMs);
  try {
    return await fetch(url, { ...options, signal: controller.signal });
  } finally {
    clearTimeout(timer);
  }
}

async function imagePart(agent, options) {
  if (agent.avatar_path) {
    const data = await readFile(resolve(agent.avatar_path));
    return { inline_data: { mime_type: mimeType(agent.avatar_path), data: data.toString("base64") } };
  }
  const avatarUrl = typeof agent.avatar_url === "string" ? agent.avatar_url : "";
  const dataMatch = avatarUrl.match(/^data:(image\/[a-zA-Z0-9.+-]+);base64,(.+)$/);
  if (dataMatch) return { inline_data: { mime_type: dataMatch[1], data: dataMatch[2] } };
  if (!avatarUrl || avatarUrl.startsWith("emoji:")) return null;

  const url = new URL(avatarUrl, options.assetBase);
  if (url.protocol !== "https:" && url.protocol !== "http:") {
    throw new Error(`Unsupported avatar URL protocol for ${agent.id}: ${url.protocol}`);
  }
  const response = await fetchWithTimeout(url, {}, options.timeoutMs);
  if (!response.ok) throw new Error(`Avatar download failed for ${agent.id}: HTTP ${response.status}`);
  const contentType = response.headers.get("content-type")?.split(";")[0] || mimeType(url.pathname);
  if (!contentType.startsWith("image/")) throw new Error(`Avatar for ${agent.id} is not an image: ${contentType}`);
  const data = Buffer.from(await response.arrayBuffer());
  if (data.length > 10 * 1024 * 1024) throw new Error(`Avatar for ${agent.id} exceeds the 10 MB input limit`);
  return { inline_data: { mime_type: contentType, data: data.toString("base64") } };
}

function promptFor(agent) {
  const emoji = typeof agent.avatar_url === "string" && agent.avatar_url.startsWith("emoji:")
    ? ` Their signature emoji is ${agent.avatar_url.slice("emoji:".length)}; include it as a small badge.`
    : "";
  return [
    `Create a cute 16-bit pixel-art full-body sprite for the AI agent named ${agent.name}.${emoji}`,
    "Match the supplied reference portrait when present. Use a transparent background, a compact chibi silhouette, crisp square pixels, a warm office palette, and no text, shadow canvas, border, or scenery. Center the entire character with transparent padding. The output will be reduced to a 64 by 64 PNG sprite.",
  ].join(" ");
}

async function generateSprite(agent, options) {
  const reference = await imagePart(agent, options);
  const parts = [{ text: promptFor(agent) }];
  if (reference) parts.push(reference);
  const endpoint = `https://generativelanguage.googleapis.com/v1beta/models/${encodeURIComponent(options.model)}:generateContent`;
  const response = await fetchWithTimeout(endpoint, {
    method: "POST",
    headers: {
      "content-type": "application/json",
      "x-goog-api-key": process.env.GEMINI_API_KEY,
    },
    body: JSON.stringify({
      contents: [{ role: "user", parts }],
      generationConfig: { responseModalities: ["TEXT", "IMAGE"] },
    }),
  }, options.timeoutMs);
  if (!response.ok) {
    const detail = (await response.text()).slice(0, 1000);
    throw new Error(`Gemini generation failed for ${agent.id}: HTTP ${response.status} ${detail}`);
  }
  const payload = await response.json();
  for (const candidate of payload.candidates ?? []) {
    for (const part of candidate.content?.parts ?? []) {
      const inline = part.inlineData ?? part.inline_data;
      if (inline?.data) return Buffer.from(inline.data, "base64");
    }
  }
  throw new Error(`Gemini returned no image for ${agent.id}`);
}

async function pixelatePng(input) {
  let sharp;
  try {
    sharp = require("sharp");
  } catch {
    throw new Error("This maintainer script requires sharp on the development machine; run npm install --no-save --package-lock=false sharp");
  }
  return sharp(input)
    .resize(16, 16, { fit: "cover", kernel: "nearest" })
    .resize(64, 64, { kernel: "nearest" })
    .png({ compressionLevel: 9, palette: true, quality: 80 })
    .toBuffer();
}

async function writeBuiltin(entryPath, source, match, builtin) {
  const replacement = `${match[1]}${JSON.stringify(builtin, null, 2)}${match[3]}`;
  const updated = source.replace(avatarPattern, replacement);
  const temporary = `${entryPath}.${process.pid}.tmp`;
  await writeFile(temporary, updated, "utf8");
  await rename(temporary, entryPath);
}

async function main() {
  const options = parseArgs(process.argv.slice(2));
  if (options.help) {
    usage();
    return;
  }
  if (!options.agents) throw new Error("--agents is required; use --help for the input format");

  const agentDocument = await readJson(options.agents);
  const agents = Array.isArray(agentDocument) ? agentDocument : agentDocument.agents;
  if (!Array.isArray(agents)) throw new Error("The agents file must contain an array or an agents array");
  let entrySource = await readFile(options.entry, "utf8");
  let { match, builtin } = extractBuiltin(entrySource);

  const selected = agents.filter((agent) => {
    if (!agent || typeof agent.id !== "string" || !agent.id || typeof agent.name !== "string") return false;
    if (options.only && !options.only.has(agent.id)) return false;
    return options.force || !Object.prototype.hasOwnProperty.call(builtin, agent.id);
  });
  if (!selected.length) {
    console.log("No sprites need generation. Existing entries are preserved.");
    return;
  }
  if (!process.env.GEMINI_API_KEY) throw new Error("GEMINI_API_KEY is required for sprite generation");

  for (const agent of selected) {
    console.log(`Generating ${agent.name} (${agent.id})...`);
    const generated = await generateSprite(agent, options);
    const png = await pixelatePng(generated);
    if (png.length >= 90 * 1024) {
      throw new Error(`Generated sprite for ${agent.id} is ${png.length} bytes; expected less than 90 KB`);
    }
    builtin[agent.id] = `data:image/png;base64,${png.toString("base64")}`;
    await writeBuiltin(options.entry, entrySource, match, builtin);
    entrySource = await readFile(options.entry, "utf8");
    ({ match, builtin } = extractBuiltin(entrySource));
    console.log(`Saved ${agent.id}: ${png.length} bytes, 64×64 PNG`);
  }
}

main().catch((error) => {
  console.error(error.message || error);
  process.exitCode = 1;
});
