import { readEmbedTheme } from "../common/embed-theme";

export const SURFACE_BRIDGE_CONNECT_MESSAGE = "multica:plugin-bridge-connect";
export const SURFACE_BRIDGE_PROTOCOL_VERSION = 2;

/** Design tokens forwarded over the bridge so a surface looks native: the embed token contract. */
export function readThemeTokens(element: Element | null): Record<string, string> {
  return readEmbedTheme(element).tokens;
}

function escapeAttribute(value: string): string {
  return value.replace(/&/g, "&amp;").replace(/"/g, "&quot;").replace(/</g, "&lt;").replace(/>/g, "&gt;");
}

function encodeUTF8(value: string): string {
  const bytes = new TextEncoder().encode(value);
  let binary = "";
  for (let index = 0; index < bytes.length; index += 0x8000) {
    binary += String.fromCharCode(...bytes.subarray(index, index + 0x8000));
  }
  return btoa(binary);
}

export interface SurfaceFrameDocumentInput {
  /** Short-lived URL on Multica's dedicated, cookie-free content origin. */
  url?: string;
  /** Inline sandboxed HTML document for single-HTTPS-domain self-hosted deployments. */
  document?: string;
  /** Single-use proof embedded in both trusted documents, never plugin code. */
  bridgeToken: string;
}

/**
 * Builds the trusted outer frame around one untrusted plugin document.
 *
 * The outer frame exists so its `frame-src` applies to only this plugin. A
 * page-wide policy would also have to allow every attachment preview origin;
 * that wider list would let a hostile surface navigate to those origins. Here
 * the only network navigation an inner frame may make is back to the exact
 * Multica content origin that served it (or `srcdoc` in inline self-host mode).
 *
 * The outer frame is host-authored and same-origin with the app. The INNER
 * frame is still `sandbox="allow-scripts"` without `allow-same-origin`, so two
 * plugins receive distinct opaque origins and cannot inspect each other.
 */
export function buildSurfaceFrameDocument({ url, document: inlineDocument, bridgeToken }: SurfaceFrameDocumentInput): string {
  if (!bridgeToken) {
    throw new Error("invalid plugin surface launch");
  }

  let frameSrcDirective: string;
  let imgSrcDirective = "img-src 'none'";
  let fontSrcDirective = "font-src 'none'";
  let configPayload: { url?: string; document?: string; bridgeToken: string };
  if (inlineDocument && inlineDocument.length > 0) {
    // about:srcdoc inherits the parent wrapper's CSP and intersects it with the
    // inner <meta> CSP, so img-src / font-src must permit data:/blob: here too
    // while sandbox="allow-scripts" (without allow-same-origin) keeps it opaque.
    frameSrcDirective = "frame-src 'self'";
    imgSrcDirective = "img-src data: blob:";
    fontSrcDirective = "font-src data:";
    configPayload = { document: inlineDocument, bridgeToken };
  } else if (url) {
    const parsed = new URL(url);
    if (parsed.protocol !== "https:" && parsed.protocol !== "http:") {
      throw new Error("invalid plugin surface launch");
    }
    frameSrcDirective = `frame-src ${parsed.origin}`;
    configPayload = { url: parsed.toString(), bridgeToken };
  } else {
    throw new Error("invalid plugin surface launch");
  }

  const config = encodeUTF8(JSON.stringify(configPayload));
  const csp = [
    "default-src 'none'",
    "script-src 'unsafe-inline'",
    "style-src 'unsafe-inline'",
    frameSrcDirective,
    "connect-src 'none'",
    imgSrcDirective,
    fontSrcDirective,
    "object-src 'none'",
    "base-uri 'none'",
    "form-action 'none'",
  ].join("; ");

  return `<!doctype html>
<html>
<head>
<meta http-equiv="Content-Security-Policy" content="${escapeAttribute(csp)}">
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<style>
html, body, #multica-plugin-root, iframe { width: 100%; height: 100%; margin: 0; padding: 0; border: 0; }
body { overflow: hidden; background: transparent; }
</style>
</head>
<body>
<div id="multica-plugin-root"></div>
<script>
(function () {
  var encoded = ${JSON.stringify(config)};
  var binary = atob(encoded);
  var bytes = new Uint8Array(binary.length);
  for (var index = 0; index < binary.length; index++) bytes[index] = binary.charCodeAt(index);
  var config = JSON.parse(new TextDecoder().decode(bytes));
  var child = document.createElement("iframe");
  child.title = "Plugin content";
  child.setAttribute("sandbox", "allow-scripts");

  var state = "launching";
  var loadCount = 0;

  function stopSurface(type) {
    if (state === "terminal") return;
    state = "terminal";
    // After connection the host owns the transferred port; this terminal
    // signal makes it close the bridge and unmount this wrapper.
    parent.postMessage({ type: type }, "*");
  }

  document.addEventListener("securitypolicyviolation", function (event) {
    if (event.effectiveDirective === "frame-src" || event.effectiveDirective === "child-src") {
      stopSurface("multica:plugin-surface-navigation-blocked");
    }
  });

  child.addEventListener("load", function () {
    loadCount += 1;
    if (loadCount > 1) stopSurface("multica:plugin-surface-navigated");
  });

  window.addEventListener("message", function (event) {
    if (!child.contentWindow || event.source !== child.contentWindow) return;
    var data = event.data || {};
    if (data.type === "multica:plugin-surface-error" || data.type === "multica:plugin-surface-navigated") {
      stopSurface(data.type);
      return;
    }
    if (data.type !== ${JSON.stringify(SURFACE_BRIDGE_CONNECT_MESSAGE)} ||
        data.version !== ${SURFACE_BRIDGE_PROTOCOL_VERSION} ||
        data.challenge !== config.bridgeToken || state !== "launching" || !event.ports[0]) return;

    state = "connected";
    parent.postMessage({
      type: ${JSON.stringify(SURFACE_BRIDGE_CONNECT_MESSAGE)},
      version: ${SURFACE_BRIDGE_PROTOCOL_VERSION},
      challenge: config.bridgeToken
    }, "*", [event.ports[0]]);
    config.bridgeToken = "";
  });

  if (config.document) {
    child.srcdoc = config.document;
    config.document = "";
  } else {
    child.src = config.url;
    config.url = "";
  }
  document.getElementById("multica-plugin-root").appendChild(child);
})();
</script>
</body>
</html>`;
}
