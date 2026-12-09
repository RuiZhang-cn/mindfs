import assert from "node:assert/strict";
import test from "node:test";
import { unified } from "unified";
import remarkParse from "remark-parse";
import remarkRehype from "remark-rehype";
import rehypeRaw from "rehype-raw";
import rehypeSanitize from "rehype-sanitize";
import {
  markdownSanitizeSchema,
  markdownUrlTransform,
  normalizeLocalFileHref,
  parseFileLocation,
  rehypeNormalizeLocalFileHrefs,
  resolveMarkdownHref,
} from "../src/services/markdownLinks.ts";

function collectLinks(node, out = []) {
  if (!node || typeof node !== "object") return out;
  if (node.type === "element" && node.tagName === "a") {
    out.push(node.properties?.href);
  }
  if (Array.isArray(node.children)) {
    for (const child of node.children) {
      collectLinks(child, out);
    }
  }
  return out;
}

test("normalizeLocalFileHref normalizes file:// casing and Windows drive links", () => {
  assert.equal(
    normalizeLocalFileHref("file:///C:/xiangmu/road-transport-boot/A.java#L62-L192"),
    "file:///C:/xiangmu/road-transport-boot/A.java#L62-L192",
  );
  assert.equal(
    normalizeLocalFileHref("FILE:///C:/xiangmu/road-transport-boot/A.java#L62"),
    "file:///C:/xiangmu/road-transport-boot/A.java#L62",
  );
  assert.equal(
    normalizeLocalFileHref("C:/xiangmu/A.java:10"),
    "file:///C:/xiangmu/A.java:10",
  );
  assert.equal(
    normalizeLocalFileHref("C:\\xiangmu\\A.java:10"),
    "file:///C:/xiangmu/A.java:10",
  );
  assert.equal(normalizeLocalFileHref("javascript:alert(1)"), "javascript:alert(1)");
});

test("markdownUrlTransform permits file: links while blocking unsafe schemes", () => {
  assert.equal(
    markdownUrlTransform("file:///C:/xiangmu/road-transport-boot/LastPositionReader.java#L62-L192"),
    "file:///C:/xiangmu/road-transport-boot/LastPositionReader.java#L62-L192",
  );
  assert.equal(markdownUrlTransform("https://example.com/a?x=1"), "https://example.com/a?x=1");
  assert.equal(markdownUrlTransform("mailto:dev@example.com"), "mailto:dev@example.com");
  assert.equal(markdownUrlTransform("docs/ops/索引.md#L10"), "docs/ops/索引.md#L10");
  assert.equal(markdownUrlTransform("javascript:alert(1)"), "");
  assert.equal(markdownUrlTransform("vbscript:msgbox(1)"), "");
  assert.equal(markdownUrlTransform("data:text/html,<script>1</script>"), "");
});

test("resolveMarkdownHref resolves file://, Windows drive, slash-drive, POSIX, and relative links", () => {
  assert.equal(
    resolveMarkdownHref(
      "",
      "file:///C:/xiangmu/road-transport-boot/src/LastPositionReader.java#L62-L192",
    ),
    "C:/xiangmu/road-transport-boot/src/LastPositionReader.java#L62-L192",
  );
  assert.equal(
    resolveMarkdownHref("", "file://localhost/C:/xiangmu/my%20file.java#L10"),
    "C:/xiangmu/my file.java#L10",
  );
  assert.equal(
    resolveMarkdownHref("", "/C:/xiangmu/road-transport-boot/A.java:12"),
    "C:/xiangmu/road-transport-boot/A.java:12",
  );
  assert.equal(
    resolveMarkdownHref("", "file:///Users/alice/project/a.ts#L10"),
    "/Users/alice/project/a.ts#L10",
  );
  assert.equal(
    resolveMarkdownHref("docs/ops/索引.md", "../关键词%20索引.md#L5"),
    "docs/关键词 索引.md#L5",
  );
});

test("parseFileLocation extracts start line and column for ranges and colon locations", () => {
  assert.deepEqual(parseFileLocation("A.java#L62"), {
    path: "A.java",
    targetLine: 62,
    targetColumn: undefined,
  });
  assert.deepEqual(parseFileLocation("A.java#L62C5"), {
    path: "A.java",
    targetLine: 62,
    targetColumn: 5,
  });
  assert.deepEqual(parseFileLocation("A.java#L62-L192"), {
    path: "A.java",
    targetLine: 62,
    targetColumn: undefined,
  });
  assert.deepEqual(parseFileLocation("A.java#L62-192"), {
    path: "A.java",
    targetLine: 62,
    targetColumn: undefined,
  });
  assert.deepEqual(parseFileLocation("A.java#L62C4-L192C10"), {
    path: "A.java",
    targetLine: 62,
    targetColumn: 4,
  });
  assert.deepEqual(parseFileLocation("C:/foo/Bar.java:65"), {
    path: "C:/foo/Bar.java",
    targetLine: 65,
    targetColumn: undefined,
  });
  assert.deepEqual(parseFileLocation("C:/foo/Bar.java:65:12"), {
    path: "C:/foo/Bar.java",
    targetLine: 65,
    targetColumn: 12,
  });
  assert.deepEqual(parseFileLocation("C:/foo/Bar.java:65-153"), {
    path: "C:/foo/Bar.java",
    targetLine: 65,
    targetColumn: undefined,
  });
  assert.deepEqual(parseFileLocation("C:/foo/Bar.java"), {
    path: "C:/foo/Bar.java",
  });
});

test("end-to-end sanitize pipeline preserves file:/// and Windows links while stripping javascript:", async () => {
  const markdown = [
    "[LastPositionReader.java](file:///C:/xiangmu/road-transport-boot/src/LastPositionReader.java#L62-L192)",
    "[Windows](C:/foo/bar.java:10)",
    "[xss](javascript:alert(1))",
  ].join("\n\n");

  const processor = unified()
    .use(remarkParse)
    .use(remarkRehype, { allowDangerousHtml: true })
    .use(rehypeRaw)
    .use(rehypeNormalizeLocalFileHrefs)
    .use(rehypeSanitize, markdownSanitizeSchema);

  const tree = await processor.run(processor.parse(markdown));
  const hrefs = collectLinks(tree).map((href) =>
    typeof href === "string" ? markdownUrlTransform(href) : href,
  );

  assert.deepEqual(hrefs, [
    "file:///C:/xiangmu/road-transport-boot/src/LastPositionReader.java#L62-L192",
    "file:///C:/foo/bar.java:10",
    undefined,
  ]);
});
