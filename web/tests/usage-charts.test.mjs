import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { createRequire } from "node:module";
import { fileURLToPath } from "node:url";
import ts from "typescript";
import vm from "node:vm";
import React from "react";
import { renderToStaticMarkup } from "react-dom/server";

// Resolve against the web/ package root, so the script works from anywhere.
const webRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const requireFromWeb = createRequire(path.join(webRoot, "package.json"));

const compilerOptions = {
  module: ts.ModuleKind.CommonJS,
  target: ts.ScriptTarget.ES2020,
  jsx: ts.JsxEmit.ReactJSX,
  esModuleInterop: true,
};

const moduleCache = new Map();

/** Compile a .ts/.tsx source and return its CommonJS exports, executed in a vm context. */
function loadModule(sourcePath) {
  const cached = moduleCache.get(sourcePath);
  if (cached) return cached;

  const source = fs.readFileSync(sourcePath, "utf8");
  const compiled = ts.transpileModule(source, {
    compilerOptions,
    fileName: path.basename(sourcePath),
  }).outputText;

  const exports = {};
  const sandbox = {
    exports,
    module: { exports },
    require: (id) => {
      if (id.startsWith(".")) {
        return loadModule(path.join(path.dirname(sourcePath), `${id.slice(2)}.ts`));
      }
      return requireFromWeb(id);
    },
  };

  vm.runInNewContext(compiled, sandbox, { filename: sourcePath });

  moduleCache.set(sourcePath, sandbox.module.exports);
  return sandbox.module.exports;
}

const charts = loadModule(path.join(webRoot, "src/components/usage/charts.tsx"));
const { UsageLineChart, UsageStackedBars, UsageDonut } = charts;
assert.equal(typeof UsageLineChart, "function", "UsageLineChart export");
assert.equal(typeof UsageStackedBars, "function", "UsageStackedBars export");
assert.equal(typeof UsageDonut, "function", "UsageDonut export");

const render = (element) => renderToStaticMarkup(element);

/** Server markup must never leak non-finite numbers or unresolved values. */
function assertClean(markup, label) {
  assert.ok(!markup.includes("NaN"), `${label}: markup contains NaN`);
  assert.ok(!markup.includes("Infinity"), `${label}: markup contains Infinity`);
  assert.ok(!markup.includes("undefined"), `${label}: markup contains undefined`);
}

function assertSvg(markup, label) {
  assert.ok(markup.includes("<svg"), `${label}: markup contains <svg`);
  assertClean(markup, label);
}

function assertEmpty(markup, label) {
  assert.ok(markup.includes("暂无数据"), `${label}: markup contains 暂无数据`);
  assertClean(markup, label);
}

// --- 1. Normal data: every chart renders an <svg> and no NaN/Infinity/undefined.

const lineMarkup = render(
  React.createElement(UsageLineChart, {
    series: [
      { label: "Input", color: "#38bdf8", points: [10, 220, 90, 340] },
      { label: "Output", color: "#f472b6", points: [5, 120, 40, 180] },
    ],
    labels: ["00:00", "06:00", "12:00", "18:00"],
  }),
);
assertSvg(lineMarkup, "UsageLineChart normal");

const barsMarkup = render(
  React.createElement(UsageStackedBars, {
    labels: ["a", "b", "c"],
    stacks: [
      { label: "Cache", color: "#22c55e", values: [120, 0, 80] },
      { label: "Fresh", color: "#f59e0b", values: [40, 260, 15] },
    ],
  }),
);
assertSvg(barsMarkup, "UsageStackedBars normal");

const donutMarkup = render(
  React.createElement(UsageDonut, {
    slices: [
      { label: "Input", value: 640, color: "#38bdf8" },
      { label: "Output", value: 320, color: "#f472b6" },
      { label: "Cache", value: 40, color: "#22c55e" },
    ],
    centerLabel: "Total",
    centerValue: "1.0K",
  }),
);
assertSvg(donutMarkup, "UsageDonut normal");

// A donut with a single slice must not degenerate into a NaN arc path.
assertSvg(
  render(
    React.createElement(UsageDonut, {
      slices: [{ label: "Input", value: 42, color: "#38bdf8" }],
    }),
  ),
  "UsageDonut single slice",
);

// --- 2. Empty data: placeholder text instead of an empty chart frame.

assertEmpty(
  render(React.createElement(UsageLineChart, { series: [], labels: [] })),
  "UsageLineChart empty",
);
assertEmpty(
  render(React.createElement(UsageStackedBars, { labels: [], stacks: [] })),
  "UsageStackedBars empty",
);
assertEmpty(
  render(React.createElement(UsageDonut, { slices: [] })),
  "UsageDonut empty",
);

// --- 3. All-zero data: no throw, placeholder with finite text.

assertEmpty(
  render(
    React.createElement(UsageLineChart, {
      series: [{ label: "Input", color: "#38bdf8", points: [0, 0, 0] }],
      labels: ["a", "b", "c"],
    }),
  ),
  "UsageLineChart all-zero",
);

assertEmpty(
  render(
    React.createElement(UsageStackedBars, {
      labels: ["a", "b"],
      stacks: [{ label: "Input", color: "#38bdf8", values: [0, 0] }],
    }),
  ),
  "UsageStackedBars all-zero",
);

assertEmpty(
  render(
    React.createElement(UsageDonut, {
      slices: [{ label: "Input", value: 0, color: "#38bdf8" }],
    }),
  ),
  "UsageDonut all-zero",
);

// --- 4. Single-point line: one label, one point, still a real chart.

const singleMarkup = render(
  React.createElement(UsageLineChart, {
    series: [{ label: "Input", color: "#38bdf8", points: [123] }],
    labels: ["x"],
  }),
);
assertSvg(singleMarkup, "UsageLineChart single point");
assert.ok(singleMarkup.includes(">x<"), "UsageLineChart single point: x label rendered");

// --- 5. Fixed maxValue axis (e.g. 0%..100% quota trend): top tick is 100%.

const quotaMarkup = render(
  React.createElement(UsageLineChart, {
    series: [{ label: "Gemini", color: "#2563eb", points: [96.22, 95.33] }],
    labels: ["t1", "t2"],
    maxValue: 100,
    formatValue: (v) => `${Math.round(v)}%`,
  }),
);
assertSvg(quotaMarkup, "UsageLineChart fixed maxValue=100");
assert.ok(quotaMarkup.includes(">100%<"), "UsageLineChart maxValue=100 renders 100% tick");

console.log("usage-charts: all assertions passed");
