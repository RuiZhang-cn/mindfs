import React from "react";
import { formatPercent, formatTokens } from "./format";

export type LineSeries = { label: string; color: string; points: number[] };

export type StackSeries = { label: string; color: string; values: number[] };

export type DonutSlice = { label: string; value: number; color: string };

const VIEW_WIDTH = 640;
const PAD = { left: 56, right: 16, top: 14, bottom: 28 };
const TICKS = 4;
const TEXT_COLOR = "var(--text-secondary, #888)";
const GRID_COLOR = "var(--border-color, rgba(148, 163, 184, 0.28))";
const EMPTY_LABEL = "暂无数据";

function numeric(value: number): number {
  return Number.isFinite(value) && value > 0 ? value : 0;
}

function maxOf(values: number[]): number {
  let max = 0;
  for (const value of values) {
    if (value > max) max = value;
  }
  return max;
}

/** Share of the axis top, clamped; a zero/absent top never divides by zero. */
function ratio(value: number, top: number): number {
  if (!Number.isFinite(top) || top <= 0) return 0;
  const share = value / top;
  if (!Number.isFinite(share)) return 0;
  return Math.min(1, Math.max(0, share));
}

function round(value: number): number {
  return Math.round(value * 100) / 100;
}

/** Tick text when the caller passes no formatter; keeps fractional ticks distinct. */
function defaultFormat(value: number): string {
  if (value >= 1000) return formatTokens(value);
  if (Number.isInteger(value)) return `${value}`;
  return value < 1 ? value.toFixed(2) : value.toFixed(1);
}

function EmptyPlaceholder({ height }: { height: number }): React.JSX.Element {
  return (
    <div
      style={{
        width: "100%",
        height,
        display: "flex",
        alignItems: "center",
        justifyContent: "center",
        color: TEXT_COLOR,
        fontSize: 12,
      }}
    >
      {EMPTY_LABEL}
    </div>
  );
}

function Legend({
  items,
}: {
  items: Array<{ label: string; color: string }>;
}): React.JSX.Element | null {
  if (items.length === 0) return null;
  return (
    <div style={{ display: "flex", flexWrap: "wrap", gap: "4px 14px", fontSize: 11, color: TEXT_COLOR }}>
      {items.map((item, index) => (
        <span key={`legend-${index}`} style={{ display: "inline-flex", alignItems: "center", gap: 6, minWidth: 0 }}>
          <span
            aria-hidden="true"
            style={{ width: 8, height: 8, borderRadius: 2, background: item.color, flexShrink: 0 }}
          />
          <span style={{ overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>{item.label}</span>
        </span>
      ))}
    </div>
  );
}

type AxisProps = {
  format: (value: number) => string;
  top: number;
  height: number;
  plotLeft: number;
  plotWidth: number;
  plotTop: number;
  plotHeight: number;
};

function YAxis({ format, top, height, plotLeft, plotWidth, plotTop, plotHeight }: AxisProps): React.JSX.Element {
  return (
    <g>
      {Array.from({ length: TICKS + 1 }, (_, index) => {
        const y = plotTop + (plotHeight * index) / TICKS;
        const value = top * (1 - index / TICKS);
        const isBaseline = index === TICKS;
        return (
          <g key={`y-${index}`}>
            <line
              x1={plotLeft}
              y1={round(y)}
              x2={round(plotLeft + plotWidth)}
              y2={round(y)}
              stroke={GRID_COLOR}
              strokeWidth={1}
              strokeDasharray={isBaseline ? undefined : "3 4"}
            />
            <text x={plotLeft - 8} y={round(y) + 4} textAnchor="end" fontSize={11} fill={TEXT_COLOR}>
              {format(value)}
            </text>
          </g>
        );
      })}
      <line x1={plotLeft} y1={plotTop} x2={plotLeft} y2={round(height - PAD.bottom)} stroke={GRID_COLOR} strokeWidth={1} />
    </g>
  );
}

function XLabels({
  labels,
  count,
  height,
  xAt,
}: {
  labels: string[];
  count: number;
  height: number;
  xAt: (index: number) => number;
}): React.JSX.Element {
  const step = Math.max(1, Math.ceil(count / 6));
  return (
    <g>
      {labels.slice(0, count).map((label, index) =>
        index % step === 0 ? (
          <text key={`x-${index}`} x={round(xAt(index))} y={height - 8} textAnchor="middle" fontSize={11} fill={TEXT_COLOR}>
            {label.length > 12 ? `${label.slice(0, 11)}…` : label}
          </text>
        ) : null,
      )}
    </g>
  );
}

export function UsageLineChart(props: {
  series: LineSeries[];
  labels: string[];
  height?: number;
  maxValue?: number;
  formatValue?: (value: number) => string;
}): React.JSX.Element {
  const { series, labels, height = 200, maxValue, formatValue } = props;
  const format = formatValue ?? defaultFormat;
  const count = series.length === 0
    ? 0
    : Math.min(labels.length, ...series.map((item) => item.points.length));
  const prepared = series.map((item) => ({
    label: item.label,
    color: item.color,
    values: item.points.slice(0, count).map(numeric),
  }));
  const dataTop = maxOf(prepared.flatMap((item) => item.values));
  const top = maxValue !== undefined && Number.isFinite(maxValue) && maxValue > 0 ? maxValue : dataTop;

  if (count <= 0 || dataTop <= 0 || top <= 0) {
    return <EmptyPlaceholder height={Math.max(80, height)} />;
  }

  const canvasHeight = Math.max(80, height);
  const plotLeft = PAD.left;
  const plotWidth = VIEW_WIDTH - PAD.left - PAD.right;
  const plotTop = PAD.top;
  const plotHeight = Math.max(1, canvasHeight - PAD.top - PAD.bottom);
  const xAt = (index: number) =>
    count === 1 ? plotLeft + plotWidth / 2 : plotLeft + (plotWidth * index) / (count - 1);
  const yAt = (value: number) => plotTop + plotHeight * (1 - ratio(value, top));
  const showDots = count <= 12;

  return (
    <div style={{ width: "100%", display: "flex", flexDirection: "column", gap: 8 }}>
      <Legend items={prepared} />
      <svg viewBox={`0 0 ${VIEW_WIDTH} ${canvasHeight}`} width="100%" role="img" style={{ display: "block" }}>
        <YAxis
          format={format}
          top={top}
          height={canvasHeight}
          plotLeft={plotLeft}
          plotWidth={plotWidth}
          plotTop={plotTop}
          plotHeight={plotHeight}
        />
        <XLabels labels={labels} count={count} height={canvasHeight} xAt={xAt} />
        {prepared.map((item, index) => (
          <g key={`series-${index}`}>
            <polyline
              points={item.values.map((value, pointIndex) => `${round(xAt(pointIndex))},${round(yAt(value))}`).join(" ")}
              fill="none"
              stroke={item.color}
              strokeWidth={2}
              strokeLinecap="round"
              strokeLinejoin="round"
            />
            {item.values.map((value, pointIndex) =>
              showDots || item.values.length === 1 ? (
                <circle
                  key={`dot-${pointIndex}`}
                  cx={round(xAt(pointIndex))}
                  cy={round(yAt(value))}
                  r={3}
                  fill={item.color}
                />
              ) : null,
            )}
          </g>
        ))}
      </svg>
    </div>
  );
}

export function UsageStackedBars(props: {
  labels: string[];
  stacks: StackSeries[];
  height?: number;
  formatValue?: (value: number) => string;
}): React.JSX.Element {
  const { labels, stacks, height = 200, formatValue } = props;
  const format = formatValue ?? defaultFormat;
  const count = stacks.length === 0
    ? 0
    : Math.min(labels.length, ...stacks.map((item) => item.values.length));
  const prepared = stacks.map((item) => ({
    label: item.label,
    color: item.color,
    values: item.values.slice(0, count).map(numeric),
  }));
  const totals = Array.from({ length: Math.max(0, count) }, (_, index) =>
    prepared.reduce((sum, item) => sum + item.values[index], 0),
  );
  const top = maxOf(totals);

  if (count <= 0 || top <= 0) {
    return <EmptyPlaceholder height={Math.max(80, height)} />;
  }

  const canvasHeight = Math.max(80, height);
  const plotLeft = PAD.left;
  const plotWidth = VIEW_WIDTH - PAD.left - PAD.right;
  const plotTop = PAD.top;
  const plotHeight = Math.max(1, canvasHeight - PAD.top - PAD.bottom);
  const slot = plotWidth / count;
  const barWidth = Math.max(1, Math.min(slot * 0.64, 48));
  const xAt = (index: number) => plotLeft + slot * (index + 0.5);
  const yAt = (value: number) => plotTop + plotHeight * (1 - ratio(value, top));

  return (
    <div style={{ width: "100%", display: "flex", flexDirection: "column", gap: 8 }}>
      <Legend items={prepared} />
      <svg viewBox={`0 0 ${VIEW_WIDTH} ${canvasHeight}`} width="100%" role="img" style={{ display: "block" }}>
        <YAxis
          format={format}
          top={top}
          height={canvasHeight}
          plotLeft={plotLeft}
          plotWidth={plotWidth}
          plotTop={plotTop}
          plotHeight={plotHeight}
        />
        <XLabels labels={labels} count={count} height={canvasHeight} xAt={xAt} />
        {totals.map((_, columnIndex) => {
          const x = xAt(columnIndex) - barWidth / 2;
          let stackTop = 0;
          return (
            <g key={`column-${columnIndex}`}>
              {prepared.map((item, stackIndex) => {
                const value = item.values[columnIndex];
                if (value <= 0) return null;
                const bottom = yAt(stackTop);
                stackTop += value;
                const upper = yAt(stackTop);
                return (
                  <rect
                    key={`segment-${stackIndex}`}
                    x={round(x)}
                    y={round(upper)}
                    width={round(barWidth)}
                    height={round(Math.max(0.6, bottom - upper))}
                    fill={item.color}
                  />
                );
              })}
            </g>
          );
        })}
      </svg>
    </div>
  );
}

function polarPoint(cx: number, cy: number, radius: number, angle: number): [number, number] {
  return [round(cx + radius * Math.cos(angle)), round(cy + radius * Math.sin(angle))];
}

function ringSegment(cx: number, cy: number, outer: number, inner: number, start: number, end: number): string {
  const largeArc = end - start > Math.PI ? 1 : 0;
  const [ox, oy] = polarPoint(cx, cy, outer, start);
  const [ex, ey] = polarPoint(cx, cy, outer, end);
  const [ix, iy] = polarPoint(cx, cy, inner, end);
  const [sx, sy] = polarPoint(cx, cy, inner, start);
  return [
    `M${ox} ${oy}`,
    `A${outer} ${outer} 0 ${largeArc} 1 ${ex} ${ey}`,
    `L${ix} ${iy}`,
    `A${inner} ${inner} 0 ${largeArc} 0 ${sx} ${sy}`,
    "Z",
  ].join(" ");
}

export function UsageDonut(props: {
  slices: DonutSlice[];
  size?: number;
  centerLabel?: string;
  centerValue?: string;
  formatValue?: (value: number) => string;
}): React.JSX.Element {
  const { slices, size = 180, centerLabel, centerValue, formatValue } = props;
  const format = formatValue ?? defaultFormat;
  const items = slices.map((item) => ({
    label: item.label,
    color: item.color,
    value: numeric(item.value),
  }));
  const total = items.reduce((sum, item) => sum + item.value, 0);
  const dimension = Math.max(60, size);

  if (items.length === 0 || total <= 0) {
    return <EmptyPlaceholder height={dimension} />;
  }

  const cx = dimension / 2;
  const cy = dimension / 2;
  const outer = dimension / 2 - 2;
  const inner = outer * 0.62;
  const positive = items.filter((item) => item.value > 0);
  let cursor = -Math.PI / 2;
  const arcs = positive.map((item, index) => {
    const sweep = (item.value / total) * Math.PI * 2;
    const start = cursor;
    // A lone slice must not close on its own start point.
    const end = index === positive.length - 1 && positive.length === 1
      ? start + Math.PI * 2 - 0.0001
      : start + sweep;
    cursor = start + sweep;
    return { key: `arc-${index}`, color: item.color, path: ringSegment(cx, cy, outer, inner, start, end) };
  });

  return (
    <div style={{ width: "100%", display: "flex", alignItems: "center", gap: 20, flexWrap: "wrap" }}>
      <svg viewBox={`0 0 ${dimension} ${dimension}`} width={dimension} height={dimension} role="img" style={{ display: "block", flexShrink: 0 }}>
        {arcs.map((arc) => (
          <path key={arc.key} d={arc.path} fill={arc.color} />
        ))}
        {centerValue ? (
          <text x={cx} y={centerLabel ? cy - 2 : cy + 5} textAnchor="middle" fontSize={dimension * 0.11} fontWeight={600} fill="currentColor">
            {centerValue}
          </text>
        ) : null}
        {centerLabel ? (
          <text x={cx} y={cy + dimension * 0.13} textAnchor="middle" fontSize={dimension * 0.07} fill={TEXT_COLOR}>
            {centerLabel}
          </text>
        ) : null}
      </svg>
      <div style={{ display: "flex", flexDirection: "column", gap: 6, flex: "1 1 150px", minWidth: 140 }}>
        {items.map((item, index) => (
          <div
            key={`slice-${index}`}
            style={{ display: "flex", alignItems: "center", gap: 8, fontSize: 11, color: TEXT_COLOR, minWidth: 0 }}
          >
            <span
              aria-hidden="true"
              style={{ width: 8, height: 8, borderRadius: 2, background: item.color, flexShrink: 0 }}
            />
            <span style={{ flex: 1, minWidth: 0, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>
              {item.label}
            </span>
            <span style={{ fontVariantNumeric: "tabular-nums", color: "var(--text-primary, inherit)", whiteSpace: "nowrap" }}>
              {format(item.value)}
            </span>
            <span style={{ fontVariantNumeric: "tabular-nums", width: 46, textAlign: "right", whiteSpace: "nowrap" }}>
              {formatPercent(item.value / total)}
            </span>
          </div>
        ))}
      </div>
    </div>
  );
}
