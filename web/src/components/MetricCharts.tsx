import { useEffect, useMemo, useRef, useState } from 'react';
import * as echarts from 'echarts/core';
import { LineChart } from 'echarts/charts';
import {
  GridComponent,
  LegendComponent,
  MarkLineComponent,
  TooltipComponent,
} from 'echarts/components';
import { CanvasRenderer } from 'echarts/renderers';
import type { ComposeOption } from 'echarts/core';
import type { LineSeriesOption } from 'echarts/charts';
import type {
  GridComponentOption,
  LegendComponentOption,
  MarkLineComponentOption,
  TooltipComponentOption,
} from 'echarts/components';

echarts.use([
  LineChart,
  GridComponent,
  LegendComponent,
  MarkLineComponent,
  TooltipComponent,
  CanvasRenderer,
]);

type EChartsOption = ComposeOption<
  | LineSeriesOption
  | GridComponentOption
  | LegendComponentOption
  | MarkLineComponentOption
  | TooltipComponentOption
>;
import { Activity, Cpu, TrendingUp } from 'lucide-react';
import type {
  AgentMetricPoint,
  ProviderBandwidthPoint,
  TrafficQuotaSnapshot,
} from '../types/models';
import {
  DEFAULT_TIMEZONE,
  bpsToMbps,
  formatBytes,
  formatChartTime,
  formatTimestamp,
  getMetricCpuPct,
  getMetricDiskPct,
  getMetricMemPct,
  getMetricRxBps,
  getMetricTxBps,
} from '../utils/format';

interface ChartThemePalette {
  textColor: string;
  subTextColor: string;
  gridLine: string;
  axisLine: string;
  tooltipBg: string;
  tooltipBorder: string;
  tooltipText: string;
}

function getPalette(isDark: boolean): ChartThemePalette {
  return isDark
    ? {
        textColor: '#e2e8f0',
        subTextColor: '#94a3b8',
        gridLine: '#1e293b',
        axisLine: '#334155',
        tooltipBg: '#0f172a',
        tooltipBorder: '#334155',
        tooltipText: '#f8fafc',
      }
    : {
        textColor: '#0f172a',
        subTextColor: '#64748b',
        gridLine: '#f1f5f9',
        axisLine: '#cbd5e1',
        tooltipBg: '#ffffff',
        tooltipBorder: '#e2e8f0',
        tooltipText: '#0f172a',
      };
}

function EChartCanvas({
  option,
  height = 280,
}: {
  option: EChartsOption;
  height?: number;
}) {
  const containerRef = useRef<HTMLDivElement | null>(null);
  const chartRef = useRef<echarts.ECharts | null>(null);

  useEffect(() => {
    const el = containerRef.current;
    if (!el) return;

    const instance = echarts.init(el);
    chartRef.current = instance;

    let observer: ResizeObserver | null = null;
    if (typeof ResizeObserver !== 'undefined') {
      observer = new ResizeObserver(() => {
        instance.resize();
      });
      observer.observe(el);
    }

    const onWindowResize = () => instance.resize();
    window.addEventListener('resize', onWindowResize);

    return () => {
      window.removeEventListener('resize', onWindowResize);
      observer?.disconnect();
      instance.dispose();
      chartRef.current = null;
    };
  }, []);

  useEffect(() => {
    chartRef.current?.setOption(option, { notMerge: true });
  }, [option]);

  return <div ref={containerRef} style={{ height }} className="w-full" />;
}

interface MetricChartsProps {
  agentMetrics: AgentMetricPoint[];
  quotaSnapshots: TrafficQuotaSnapshot[];
  providerBandwidth: ProviderBandwidthPoint[];
  resolution?: string;
  timezone?: string;
  isDark: boolean;
  includeDateOnAxis: boolean;
  loading?: boolean;
}

export function MetricCharts({
  agentMetrics,
  quotaSnapshots,
  providerBandwidth,
  resolution,
  timezone = DEFAULT_TIMEZONE,
  isDark,
  includeDateOnAxis,
  loading = false,
}: MetricChartsProps) {
  const [rateSource, setRateSource] = useState<'agent' | 'provider'>(() =>
    agentMetrics.length === 0 && providerBandwidth.length > 0 ? 'provider' : 'agent'
  );

  // Auto-switch to provider if agent has no points and provider has points on initial load
  useEffect(() => {
    if (agentMetrics.length === 0 && providerBandwidth.length > 0) {
      setRateSource('provider');
    }
  }, [agentMetrics.length, providerBandwidth.length]);

  const palette = useMemo(() => getPalette(isDark), [isDark]);

  // 1. Bandwidth Graph (Cumulative Official Quota Curve + Quota Red markLine)
  const bandwidthOption = useMemo<EChartsOption>(() => {
    const sorted = [...quotaSnapshots].sort((a, b) => a.ts - b.ts);
    const latestQuotaBytes = sorted.length > 0 ? sorted[sorted.length - 1].total_bytes : 0;
    const quotaGB = latestQuotaBytes / 1024 ** 3;
    const maxUsedGB = sorted.reduce(
      (max, item) => Math.max(max, item.used_bytes / 1024 ** 3),
      0
    );
    const yMax = Math.max(quotaGB * 1.08, maxUsedGB * 1.1, 1);

    const seriesData = sorted.map((s) => [s.ts * 1000, Number((s.used_bytes / 1024 ** 3).toFixed(3))]);

    return {
      animationDuration: 300,
      tooltip: {
        trigger: 'axis',
        backgroundColor: palette.tooltipBg,
        borderColor: palette.tooltipBorder,
        textStyle: { color: palette.tooltipText, fontSize: 12 },
        formatter: (params: unknown) => {
          const list = Array.isArray(params) ? params : [params];
          const first = list[0] as { value?: [number, number] } | undefined;
          if (!first?.value) return '';
          const tsSec = Math.floor(first.value[0] / 1000);
          const usedBytes = first.value[1] * 1024 ** 3;
          const pct = latestQuotaBytes > 0 ? ((usedBytes / latestQuotaBytes) * 100).toFixed(1) : '—';
          return [
            `<div style="font-weight:600;margin-bottom:4px;">${formatTimestamp(tsSec, timezone)}</div>`,
            `<div>官方累计已用：<b>${formatBytes(usedBytes)}</b> (${pct}%)</div>`,
            latestQuotaBytes > 0
              ? `<div style="color:#ef4444;">配额上限：${formatBytes(latestQuotaBytes)}</div>`
              : '',
          ].join('');
        },
      },
      grid: { top: 28, right: 24, bottom: 32, left: 64 },
      xAxis: {
        type: 'time',
        axisLine: { lineStyle: { color: palette.axisLine } },
        axisLabel: {
          color: palette.subTextColor,
          fontSize: 11,
          formatter: (val: number) =>
            formatChartTime(Math.floor(val / 1000), timezone, includeDateOnAxis),
        },
      },
      yAxis: {
        type: 'value',
        min: 0,
        max: Number(yMax.toFixed(2)),
        splitLine: { lineStyle: { color: palette.gridLine } },
        axisLabel: {
          color: palette.subTextColor,
          fontSize: 11,
          formatter: (val: number) => formatBytes(val * 1024 ** 3),
        },
      },
      series: [
        {
          name: '累计已用流量',
          type: 'line',
          smooth: true,
          showSymbol: sorted.length <= 20,
          symbolSize: 5,
          data: seriesData,
          lineStyle: { color: '#6366f1', width: 2.5 },
          itemStyle: { color: '#6366f1' },
          areaStyle: {
            color: new echarts.graphic.LinearGradient(0, 0, 0, 1, [
              { offset: 0, color: 'rgba(99, 102, 241, 0.28)' },
              { offset: 1, color: 'rgba(99, 102, 241, 0.02)' },
            ]),
          },
          markLine:
            latestQuotaBytes > 0
              ? {
                  silent: true,
                  symbol: ['none', 'none'],
                  lineStyle: { color: '#ef4444', type: 'dashed', width: 1.5 },
                  label: {
                    position: 'insideEndTop',
                    formatter: `配额上限 ${formatBytes(latestQuotaBytes)}`,
                    color: '#ef4444',
                    fontSize: 11,
                  },
                  data: [{ yAxis: Number(quotaGB.toFixed(3)) }],
                }
              : undefined,
        },
      ],
    };
  }, [quotaSnapshots, palette, timezone, includeDateOnAxis]);

  // 2. Transfer Rate (RX / TX / Total Mbps — Agent vs Provider Cloud Monitor)
  const transferOption = useMemo<EChartsOption>(() => {
    const points =
      rateSource === 'agent'
        ? [...agentMetrics]
            .sort((a, b) => a.ts - b.ts)
            .map((m) => {
              const rx = bpsToMbps(getMetricRxBps(m));
              const tx = bpsToMbps(getMetricTxBps(m));
              return { ts: m.ts, rx, tx, total: rx + tx };
            })
        : [...providerBandwidth]
            .sort((a, b) => a.ts - b.ts)
            .map((p) => {
              const rx = bpsToMbps(p.rx_bps);
              const tx = bpsToMbps(p.tx_bps);
              return { ts: p.ts, rx, tx, total: rx + tx };
            });

    return {
      animationDuration: 300,
      tooltip: {
        trigger: 'axis',
        backgroundColor: palette.tooltipBg,
        borderColor: palette.tooltipBorder,
        textStyle: { color: palette.tooltipText, fontSize: 12 },
        formatter: (params: unknown) => {
          const list = (Array.isArray(params) ? params : [params]) as Array<{
            seriesName?: string;
            marker?: string;
            value?: [number, number];
          }>;
          const tsMs = list[0]?.value?.[0];
          if (!tsMs) return '';
          const header = `<div style="font-weight:600;margin-bottom:4px;">${formatTimestamp(
            Math.floor(tsMs / 1000),
            timezone
          )}</div>`;
          const rows = list.map(
            (item) =>
              `<div style="display:flex;justify-content:space-between;gap:14px;"><span>${item.marker || ''}${
                item.seriesName || ''
              }</span><b>${Number(item.value?.[1] ?? 0).toFixed(2)} Mbps</b></div>`
          );
          return header + rows.join('');
        },
      },
      legend: {
        top: 0,
        right: 12,
        textStyle: { color: palette.subTextColor, fontSize: 11 },
      },
      grid: { top: 32, right: 24, bottom: 32, left: 60 },
      xAxis: {
        type: 'time',
        axisLine: { lineStyle: { color: palette.axisLine } },
        axisLabel: {
          color: palette.subTextColor,
          fontSize: 11,
          formatter: (val: number) =>
            formatChartTime(Math.floor(val / 1000), timezone, includeDateOnAxis),
        },
      },
      yAxis: {
        type: 'value',
        min: 0,
        splitLine: { lineStyle: { color: palette.gridLine } },
        axisLabel: {
          color: palette.subTextColor,
          fontSize: 11,
          formatter: (val: number) => `${val} Mbps`,
        },
      },
      series: [
        {
          name: '入站 RX',
          type: 'line',
          smooth: true,
          showSymbol: false,
          data: points.map((p) => [p.ts * 1000, Number(p.rx.toFixed(3))]),
          lineStyle: { color: '#10b981', width: 2 },
          itemStyle: { color: '#10b981' },
          areaStyle: { color: 'rgba(16, 185, 129, 0.12)' },
        },
        {
          name: '出站 TX',
          type: 'line',
          smooth: true,
          showSymbol: false,
          data: points.map((p) => [p.ts * 1000, Number(p.tx.toFixed(3))]),
          lineStyle: { color: '#3b82f6', width: 2 },
          itemStyle: { color: '#3b82f6' },
          areaStyle: { color: 'rgba(59, 130, 246, 0.12)' },
        },
        {
          name: '总速率 Total',
          type: 'line',
          smooth: true,
          showSymbol: false,
          data: points.map((p) => [p.ts * 1000, Number(p.total.toFixed(3))]),
          lineStyle: { color: '#8b5cf6', width: 1.5, type: 'dashed' },
          itemStyle: { color: '#8b5cf6' },
        },
      ],
    };
  }, [agentMetrics, providerBandwidth, rateSource, palette, timezone, includeDateOnAxis]);

  // 3. System Resources (CPU / RAM / Disk % + Load1 right axis)
  const systemOption = useMemo<EChartsOption>(() => {
    const sorted = [...agentMetrics].sort((a, b) => a.ts - b.ts);
    const hasLoad = sorted.some((m) => typeof m.load1 === 'number');

    const series: EChartsOption['series'] = [
      {
        name: 'CPU %',
        type: 'line',
        smooth: true,
        showSymbol: false,
        yAxisIndex: 0,
        data: sorted.map((m) => [m.ts * 1000, Number(getMetricCpuPct(m).toFixed(2))]),
        lineStyle: { color: '#3b82f6', width: 2 },
        itemStyle: { color: '#3b82f6' },
      },
      {
        name: '内存 %',
        type: 'line',
        smooth: true,
        showSymbol: false,
        yAxisIndex: 0,
        data: sorted.map((m) => [m.ts * 1000, Number(getMetricMemPct(m).toFixed(2))]),
        lineStyle: { color: '#10b981', width: 2 },
        itemStyle: { color: '#10b981' },
      },
      {
        name: '磁盘 %',
        type: 'line',
        smooth: true,
        showSymbol: false,
        yAxisIndex: 0,
        data: sorted.map((m) => [m.ts * 1000, Number(getMetricDiskPct(m).toFixed(2))]),
        lineStyle: { color: '#f59e0b', width: 2 },
        itemStyle: { color: '#f59e0b' },
      },
    ];

    if (hasLoad) {
      series.push({
        name: 'Load (1m)',
        type: 'line',
        smooth: true,
        showSymbol: false,
        yAxisIndex: 1,
        data: sorted
          .filter((m) => typeof m.load1 === 'number')
          .map((m) => [m.ts * 1000, Number((m.load1 ?? 0).toFixed(2))]),
        lineStyle: { color: '#ec4899', width: 1.5, type: 'dotted' },
        itemStyle: { color: '#ec4899' },
      });
    }

    return {
      animationDuration: 300,
      tooltip: {
        trigger: 'axis',
        backgroundColor: palette.tooltipBg,
        borderColor: palette.tooltipBorder,
        textStyle: { color: palette.tooltipText, fontSize: 12 },
        formatter: (params: unknown) => {
          const list = (Array.isArray(params) ? params : [params]) as Array<{
            seriesName?: string;
            marker?: string;
            value?: [number, number];
          }>;
          const tsMs = list[0]?.value?.[0];
          if (!tsMs) return '';
          const header = `<div style="font-weight:600;margin-bottom:4px;">${formatTimestamp(
            Math.floor(tsMs / 1000),
            timezone
          )}</div>`;
          const rows = list.map((item) => {
            const isLoad = item.seriesName?.includes('Load');
            const val = Number(item.value?.[1] ?? 0).toFixed(isLoad ? 2 : 1);
            return `<div style="display:flex;justify-content:space-between;gap:14px;"><span>${
              item.marker || ''
            }${item.seriesName || ''}</span><b>${val}${isLoad ? '' : '%'}</b></div>`;
          });
          return header + rows.join('');
        },
      },
      legend: {
        top: 0,
        right: 12,
        textStyle: { color: palette.subTextColor, fontSize: 11 },
      },
      grid: { top: 32, right: hasLoad ? 48 : 24, bottom: 32, left: 50 },
      xAxis: {
        type: 'time',
        axisLine: { lineStyle: { color: palette.axisLine } },
        axisLabel: {
          color: palette.subTextColor,
          fontSize: 11,
          formatter: (val: number) =>
            formatChartTime(Math.floor(val / 1000), timezone, includeDateOnAxis),
        },
      },
      yAxis: [
        {
          type: 'value',
          min: 0,
          max: 100,
          splitLine: { lineStyle: { color: palette.gridLine } },
          axisLabel: {
            color: palette.subTextColor,
            fontSize: 11,
            formatter: '{value}%',
          },
        },
        ...(hasLoad
          ? [
              {
                type: 'value' as const,
                min: 0,
                splitLine: { show: false },
                axisLabel: {
                  color: palette.subTextColor,
                  fontSize: 11,
                },
              },
            ]
          : []),
      ],
      series,
    };
  }, [agentMetrics, palette, timezone, includeDateOnAxis]);

  const activeTransferCount =
    rateSource === 'agent' ? agentMetrics.length : providerBandwidth.length;

  return (
    <div className="space-y-5">
      {/* Panel 1: Bandwidth Graph */}
      <section className="rounded-xl border border-slate-200 bg-white p-5 shadow-xs dark:border-slate-800 dark:bg-slate-900">
        <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <TrendingUp className="h-4.5 w-4.5 text-indigo-500" />
            <h3 className="text-sm font-semibold text-slate-900 dark:text-slate-100">
              Bandwidth Graph · 运营商累计流量趋势
            </h3>
          </div>
          <span className="text-xs text-slate-500 dark:text-slate-400 tabular-nums">
            共 {quotaSnapshots.length} 个官方快照点
          </span>
        </div>

        {loading && quotaSnapshots.length === 0 ? (
          <ChartPlaceholder text="正在加载官方流量趋势..." />
        ) : quotaSnapshots.length === 0 ? (
          <ChartPlaceholder text="所选时间范围内暂无运营商官方流量快照（RackNerd 接入后将按周期自动累积采样点）" />
        ) : (
          <EChartCanvas option={bandwidthOption} height={270} />
        )}
      </section>

      {/* Panel 2: Transfer Rate */}
      <section className="rounded-xl border border-slate-200 bg-white p-5 shadow-xs dark:border-slate-800 dark:bg-slate-900">
        <div className="mb-3 flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-2">
            <Activity className="h-4.5 w-4.5 text-emerald-500" />
            <h3 className="text-sm font-semibold text-slate-900 dark:text-slate-100">
              Transfer Rate · 带宽传输速率 (Mbps)
            </h3>
            {resolution && rateSource === 'agent' ? (
              <span className="rounded bg-slate-100 px-1.5 py-0.5 text-[11px] text-slate-500 dark:bg-slate-800 dark:text-slate-400">
                粒度：{resolution === 'raw' ? '5s 原始' : `${resolution} 聚合`}
              </span>
            ) : null}
          </div>

          <div className="inline-flex rounded-lg border border-slate-200 bg-slate-50 p-0.5 text-xs dark:border-slate-700 dark:bg-slate-800/80">
            <button
              type="button"
              onClick={() => setRateSource('agent')}
              className={`rounded-md px-2.5 py-1 font-medium transition-colors ${
                rateSource === 'agent'
                  ? 'bg-white text-slate-900 shadow-xs dark:bg-slate-900 dark:text-white'
                  : 'text-slate-600 hover:text-slate-900 dark:text-slate-400 dark:hover:text-white'
              }`}
            >
              本机 Agent 实时 ({agentMetrics.length})
            </button>
            <button
              type="button"
              onClick={() => setRateSource('provider')}
              className={`rounded-md px-2.5 py-1 font-medium transition-colors ${
                rateSource === 'provider'
                  ? 'bg-white text-slate-900 shadow-xs dark:bg-slate-900 dark:text-white'
                  : 'text-slate-600 hover:text-slate-900 dark:text-slate-400 dark:hover:text-white'
              }`}
            >
              运营商云监控 ({providerBandwidth.length})
            </button>
          </div>
        </div>

        {loading && activeTransferCount === 0 ? (
          <ChartPlaceholder text="正在加载带宽传输速率..." />
        ) : activeTransferCount === 0 ? (
          <ChartPlaceholder
            text={
              rateSource === 'agent'
                ? '所选时间范围内暂无本机 Agent 速率数据（请确认 Agent 已安装并在线）'
                : '所选时间范围内暂无运营商云监控曲线（腾讯云 Lighthouse / CVM 支持历史云监控回溯；RackNerd 建议使用本机 Agent 曲线）'
            }
          />
        ) : (
          <EChartCanvas option={transferOption} height={280} />
        )}
      </section>

      {/* Panel 3: System Resources */}
      <section className="rounded-xl border border-slate-200 bg-white p-5 shadow-xs dark:border-slate-800 dark:bg-slate-900">
        <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <Cpu className="h-4.5 w-4.5 text-sky-500" />
            <h3 className="text-sm font-semibold text-slate-900 dark:text-slate-100">
              System Resources · 主机系统资源 (CPU / 内存 / 磁盘 / Load)
            </h3>
          </div>
          {resolution ? (
            <span className="text-xs text-slate-500 dark:text-slate-400">
              采样精度：{resolution === 'raw' ? '原始 5 秒点（含 Load 1m）' : `${resolution} 降采样均值`}
            </span>
          ) : null}
        </div>

        {loading && agentMetrics.length === 0 ? (
          <ChartPlaceholder text="正在加载系统资源曲线..." />
        ) : agentMetrics.length === 0 ? (
          <ChartPlaceholder text="所选时间范围内暂无 Agent 主机资源数据" />
        ) : (
          <EChartCanvas option={systemOption} height={270} />
        )}
      </section>
    </div>
  );
}

function ChartPlaceholder({ text }: { text: string }) {
  return (
    <div className="flex h-56 items-center justify-center rounded-lg border border-dashed border-slate-200 bg-slate-50/60 px-6 text-center text-sm text-slate-500 dark:border-slate-800 dark:bg-slate-950/40 dark:text-slate-400">
      {text}
    </div>
  );
}
