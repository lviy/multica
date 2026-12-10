import { afterEach, describe, expect, it } from "vitest";
import {
  buildSelectionPinTarget,
  detectCodeLanguage,
  extractPinTarget,
  extractTableMarkdown,
  hashPinContent,
  shouldDeferPinContextMenu,
  wrapCodeFence,
} from "./extract-pin-target";

afterEach(() => {
  window.getSelection()?.removeAllRanges();
  document.body.innerHTML = "";
});

function selectNodeText(node: Text, start = 0, end = node.textContent?.length ?? 0) {
  const range = document.createRange();
  range.setStart(node, start);
  range.setEnd(node, end);
  const selection = window.getSelection()!;
  selection.removeAllRanges();
  selection.addRange(range);
  return selection;
}

describe("extractPinTarget", () => {
  it("extracts active plain-text selection intersecting the right-click target", () => {
    const container = document.createElement("div");
    const p = document.createElement("p");
    const textNode = document.createTextNode("Hello Multica pinned panel");
    p.appendChild(textNode);
    container.appendChild(p);
    document.body.appendChild(container);

    const selection = selectNodeText(textNode, 6, 13); // "Multica"
    const extracted = extractPinTarget({
      container,
      target: p,
      sourceKey: "chat-msg:42",
      selection,
    });

    expect(extracted).toEqual({
      kind: "selection",
      content: "Multica",
      plainText: "Multica",
      dedupeKey: `chat-msg:42:selection:${hashPinContent("Multica")}`,
      language: undefined,
    });
  });

  it("ignores selections that do not intersect the right-click target", () => {
    const container = document.createElement("div");
    const p1 = document.createElement("p");
    const p2 = document.createElement("p");
    const text1 = document.createTextNode("Selected paragraph");
    p1.appendChild(text1);
    p2.textContent = "Other paragraph";
    container.append(p1, p2);
    document.body.appendChild(container);

    const selection = selectNodeText(text1);
    const extracted = extractPinTarget({
      container,
      target: p2,
      sourceKey: "chat-msg:42",
      selection,
    });

    expect(extracted).toBeNull();
  });

  it("preserves language fence when selection lies inside a <pre> code block", () => {
    const container = document.createElement("div");
    const pre = document.createElement("pre");
    const code = document.createElement("code");
    code.className = "hljs language-typescript";
    const textNode = document.createTextNode("const answer = 42;\nconsole.log(answer);");
    code.appendChild(textNode);
    pre.appendChild(code);
    container.appendChild(pre);
    document.body.appendChild(container);

    const selection = selectNodeText(textNode, 0, 18); // "const answer = 42;"
    const extracted = extractPinTarget({
      container,
      target: code,
      sourceKey: "chat-msg:9",
      selection,
    });

    expect(extracted).toEqual({
      kind: "selection",
      content: "```typescript\nconst answer = 42;\n```",
      plainText: "const answer = 42;",
      dedupeKey: `chat-msg:9:selection:${hashPinContent("```typescript\nconst answer = 42;\n```")}`,
      language: "typescript",
    });
  });

  it("extracts full <pre> code block with detected language when no text is selected", () => {
    const container = document.createElement("div");
    container.innerHTML =
      '<div class="code-block-wrapper"><pre><code class="hljs language-python">def hi():\n    return "ok"\n</code></pre></div>';
    document.body.appendChild(container);

    const code = container.querySelector("code")!;
    const extracted = extractPinTarget({
      container,
      target: code,
      sourceKey: "issue-comment:7",
    });

    expect(extracted?.kind).toBe("code");
    expect(extracted?.language).toBe("python");
    expect(extracted?.plainText).toBe('def hi():\n    return "ok"');
    expect(extracted?.content).toBe('```python\ndef hi():\n    return "ok"\n```');
    expect(extracted?.dedupeKey).toBe(
      `issue-comment:7:code:${hashPinContent(extracted!.content)}`,
    );
  });

  it("uses longer backtick fences when code contains triple backticks", () => {
    const fenced = wrapCodeFence("```md\nhello\n```", "markdown");
    expect(fenced).toBe("````markdown\n```md\nhello\n```\n````");
  });

  it("extracts <table> as GFM Markdown and escapes pipe characters", () => {
    const container = document.createElement("div");
    container.innerHTML = `
      <table>
        <thead>
          <tr><th>Name</th><th>Value</th></tr>
        </thead>
        <tbody>
          <tr><td>A | B</td><td>100</td></tr>
          <tr><td>  Multi\n  Space </td><td>200</td></tr>
        </tbody>
      </table>
    `;
    document.body.appendChild(container);

    const cell = container.querySelector("td")!;
    const extracted = extractPinTarget({
      container,
      target: cell,
      sourceKey: "chat-msg:11",
    });

    const expectedMd = [
      "| Name | Value |",
      "| --- | --- |",
      "| A \\| B | 100 |",
      "| Multi Space | 200 |",
    ].join("\n");

    expect(extracted).toEqual({
      kind: "table",
      content: expectedMd,
      plainText: expectedMd,
      dedupeKey: `chat-msg:11:table:${hashPinContent(expectedMd)}`,
    });
    expect(extractTableMarkdown(container.querySelector("table")!)).toBe(expectedMd);
  });

  it("returns null on plain paragraphs with no selection", () => {
    const container = document.createElement("div");
    const p = document.createElement("p");
    p.textContent = "Just a normal paragraph";
    container.appendChild(p);
    document.body.appendChild(container);

    expect(
      extractPinTarget({
        container,
        target: p,
        sourceKey: "chat-msg:1",
      }),
    ).toBeNull();
  });

  it("supports buildSelectionPinTarget for pre-captured Desktop selectionActions", () => {
    const pre = document.createElement("pre");
    pre.setAttribute("data-language", "bash");
    const code = document.createElement("code");
    code.textContent = "pnpm test";
    pre.appendChild(code);

    expect(detectCodeLanguage(pre)).toBe("bash");
    const target = buildSelectionPinTarget("issue-comment:5", "pnpm test", code, pre);
    expect(target?.kind).toBe("selection");
    expect(target?.content).toBe("```bash\npnpm test\n```");
    expect(target?.plainText).toBe("pnpm test");
  });

  it("defers context menu for links, images, editable fields, and content-menu elements", () => {
    const root = document.createElement("div");
    root.innerHTML = `
      <a href="https://example.com"><span>Link</span></a>
      <img src="/a.png" alt="a" />
      <div data-context-menu-content=""><span>Attachment</span></div>
      <input type="text" />
      <p>Normal</p>
      <pre><code>code</code></pre>
      <table><tr><td>cell</td></tr></table>
    `;
    document.body.appendChild(root);

    expect(shouldDeferPinContextMenu(root.querySelector("a span"))).toBe(true);
    expect(shouldDeferPinContextMenu(root.querySelector("img"))).toBe(true);
    expect(shouldDeferPinContextMenu(root.querySelector("[data-context-menu-content] span"))).toBe(
      true,
    );
    expect(shouldDeferPinContextMenu(root.querySelector("input"))).toBe(true);
    expect(shouldDeferPinContextMenu(root.querySelector("p"))).toBe(false);
    expect(shouldDeferPinContextMenu(root.querySelector("code"))).toBe(false);
    expect(shouldDeferPinContextMenu(root.querySelector("td"))).toBe(false);
  });
});
