import React from 'react';
import {
  Line, XAxis, YAxis, CartesianGrid, Tooltip, ResponsiveContainer, Area, ComposedChart,
} from 'recharts';
import { TrendingUp, RefreshCw, AlertTriangle } from 'lucide-react';
import type { ActiveTagMeta, CurveType, DataPoint, ScalingMode, TagStat } from './types';
import { useI18n } from '../../i18n';
import { useTheme } from '../../theme';

export interface TrendChartProps {
  chartContainerRef: React.RefObject<HTMLDivElement | null>;
  chartData: DataPoint[];
  activeTags: ActiveTagMeta[];
  tagVisibility: Record<string, boolean>;
  onToggleVisibility: (id: string) => void;
  scalingMode: ScalingMode;
  curveType: CurveType;
  showAreaGradient: boolean;
  showGrid: boolean;
  showDataPoints: boolean;
  isLoading: boolean;
  hasHistoryResponse: boolean;
  dataError: string | null;
  outOfRangeTags: TagStat[];
}

export default function TrendChart({
  chartContainerRef,
  chartData,
  activeTags,
  tagVisibility,
  onToggleVisibility,
  scalingMode,
  curveType,
  showAreaGradient,
  showGrid,
  showDataPoints,
  isLoading,
  hasHistoryResponse,
  dataError,
  outOfRangeTags,
}: TrendChartProps): React.JSX.Element {
  const { t } = useI18n();
  const { isDark } = useTheme();

  const gridStroke = isDark ? '#1e293b' : '#f1f5f9';
  const axisLineStroke = isDark ? '#334155' : '#cbd5e1';
  const axisTickColor = isDark ? '#94a3b8' : '#64748b';

  return (
    <div className="lg:col-span-8 bg-white dark:bg-slate-900 rounded-xl border border-slate-200 dark:border-slate-800 shadow-sm p-5 flex flex-col">
      <div className="flex flex-wrap items-center justify-between gap-2 mb-4">
        <div>
          <h3 className="font-bold text-slate-800 dark:text-slate-100 text-sm flex items-center gap-2">
            <TrendingUp className="w-4 h-4 text-indigo-600 dark:text-indigo-400" />
            {t('hist.chart.title')}
          </h3>
          <p className="text-xs text-slate-500 dark:text-slate-400 mt-0.5">
            {scalingMode === 'normalized' ? t('hist.chart.normDesc') : t('hist.chart.rawDesc')}
          </p>
        </div>

        <div className="flex items-center gap-2 text-xs font-mono tabular-nums bg-slate-50 dark:bg-slate-800 px-2.5 py-1 rounded border border-slate-200 dark:border-slate-700 text-slate-600 dark:text-slate-300">
          {isLoading ? (
            <span className="flex items-center gap-1.5 text-indigo-600 dark:text-indigo-400">
              <RefreshCw className="w-3 h-3 animate-spin" /> {t('hist.chart.querying')}
            </span>
          ) : (
            <span>{t('hist.chart.points', { n: chartData.length })}</span>
          )}
        </div>
      </div>

      {dataError && (
        <div className="mb-3 px-3 py-2 rounded-lg bg-rose-50 dark:bg-rose-500/15 border border-rose-200 dark:border-rose-500/35 text-xs text-rose-700 dark:text-rose-300 flex items-center gap-2">
          <AlertTriangle className="w-3.5 h-3.5 shrink-0" />
          <span>{t('hist.queryFailed', { error: dataError })}</span>
        </div>
      )}
      {!isLoading && !dataError && hasHistoryResponse && chartData.length === 0 && (
        <div className="mb-3 px-3 py-2 rounded-lg bg-slate-50 dark:bg-slate-800/60 border border-slate-200 dark:border-slate-700 text-xs text-slate-500 dark:text-slate-400">
          {t('hist.noData')}
        </div>
      )}
      {outOfRangeTags.length > 0 && (
        <div className="mb-3 px-3 py-2 rounded-lg bg-amber-50 dark:bg-amber-500/15 border border-amber-200 dark:border-amber-500/35 text-xs text-amber-800 dark:text-amber-300 flex items-center gap-2">
          <AlertTriangle className="w-3.5 h-3.5 shrink-0" />
          <span>
            {t('hist.range.warning', { n: outOfRangeTags.length })}{' '}
            {outOfRangeTags.map((s) => `${s.name} ${s.outOfRange}`).join('、')}
          </span>
        </div>
      )}

      {/* Recharts Container */}
      <div ref={chartContainerRef} className="h-[380px] w-full relative">
        <ResponsiveContainer width="100%" height="100%">
          <ComposedChart data={chartData} margin={{ top: 10, right: 25, bottom: 10, left: 10 }}>
            <defs>
              {activeTags.map((tag) => (
                <linearGradient key={`grad_${tag.id}`} id={`grad_${tag.id}`} x1="0" y1="0" x2="0" y2="1">
                  <stop offset="5%" stopColor={tag.color} stopOpacity={isDark ? 0.35 : 0.25} />
                  <stop offset="95%" stopColor={tag.color} stopOpacity={0.0} />
                </linearGradient>
              ))}
            </defs>

            {showGrid && <CartesianGrid strokeDasharray="3 3" stroke={gridStroke} vertical={false} />}

            <XAxis
              dataKey="timestamp"
              stroke={axisTickColor}
              fontSize={11}
              tickLine={false}
              axisLine={{ stroke: axisLineStroke }}
              minTickGap={40}
            />

            <YAxis
              stroke={axisTickColor}
              fontSize={11}
              tickLine={false}
              axisLine={{ stroke: axisLineStroke }}
              unit={scalingMode === 'normalized' ? '%' : ''}
              domain={scalingMode === 'normalized' ? [0, 100] : ['auto', 'auto']}
              tickFormatter={(val) => Number(val).toFixed(scalingMode === 'normalized' ? 0 : 1)}
            />

            <Tooltip
              contentStyle={{
                borderRadius: '10px',
                border: `1px solid ${isDark ? '#334155' : '#e2e8f0'}`,
                boxShadow: '0 10px 15px -3px rgb(0 0 0 / 0.2)',
                backgroundColor: isDark ? '#0f172a' : '#ffffff',
                color: isDark ? '#f1f5f9' : '#0f172a',
                fontSize: '12px',
                padding: '10px 14px',
              }}
              labelStyle={{ fontWeight: 'bold', color: isDark ? '#f8fafc' : '#0f172a', marginBottom: '6px' }}
              formatter={(value: unknown, name: unknown, item: { dataKey?: unknown; payload?: Record<string, unknown> }) => {
                const key = typeof item?.dataKey === 'string' ? item.dataKey : String(name ?? '');
                const tag = activeTags.find((at) => at.id === key || `${at.id}_norm` === key || at.name === name);
                if (!tag) return [String(value ?? ''), String(name ?? '')];
                const rawVal = item?.payload?.[tag.id];
                return [
                  scalingMode === 'normalized'
                    ? `${Number(value).toFixed(1)}% (Raw ${rawVal !== undefined ? rawVal : '—'} ${tag.unit})`
                    : `${value} ${tag.unit}`,
                  tag.name,
                ];
              }}
            />

            {activeTags.map((tag) => {
              const isVisible = tagVisibility[tag.id] !== false;
              if (!isVisible) return null;
              const dataKey = scalingMode === 'normalized' ? `${tag.id}_norm` : tag.id;
              return (
                <React.Fragment key={tag.id}>
                  {showAreaGradient && (
                    <Area
                      type={curveType}
                      dataKey={dataKey}
                      fill={`url(#grad_${tag.id})`}
                      stroke="none"
                      tooltipType="none"
                      isAnimationActive={false}
                    />
                  )}
                  <Line
                    type={curveType}
                    dataKey={dataKey}
                    name={tag.name}
                    stroke={tag.color}
                    strokeWidth={2.2}
                    dot={showDataPoints ? { r: 2.5, fill: tag.color } : false}
                    activeDot={{ r: 6, fill: tag.color, stroke: isDark ? '#0f172a' : '#ffffff', strokeWidth: 2 }}
                    isAnimationActive={false}
                  />
                </React.Fragment>
              );
            })}
          </ComposedChart>
        </ResponsiveContainer>
      </div>

      {/* Interactive Chart Legend */}
      <div className="mt-3 pt-3 border-t border-slate-100 dark:border-slate-800 flex flex-wrap items-center justify-center gap-3 text-xs">
        {activeTags.map((tag) => {
          const isVisible = tagVisibility[tag.id] !== false;
          return (
            <button
              key={tag.id}
              type="button"
              onClick={() => onToggleVisibility(tag.id)}
              className={`flex items-center gap-2 px-2.5 py-1 rounded-md transition-all ${
                isVisible
                  ? 'bg-slate-100 dark:bg-slate-800 text-slate-800 dark:text-slate-100 font-semibold'
                  : 'text-slate-400 opacity-50 line-through'
              }`}
            >
              <span className="w-2.5 h-2.5 rounded-full shrink-0" style={{ backgroundColor: tag.color }} />
              <span>{tag.name}</span>
              <span className="text-[11px] font-mono text-slate-500 dark:text-slate-400">[{tag.unit || 'unit'}]</span>
            </button>
          );
        })}
      </div>
    </div>
  );
}
