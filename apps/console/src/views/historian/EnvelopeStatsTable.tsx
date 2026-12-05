import React, { useMemo, useState } from 'react';
import { BarChart2, AlertTriangle, ArrowUp, ArrowDown, ArrowUpDown } from 'lucide-react';
import type { ActiveTagMeta, TagStat, TimePreset } from './types';
import { useI18n } from '../../i18n';

type StatSortKey = 'name' | 'current' | 'min' | 'max' | 'avg' | 'stdDev';

export interface EnvelopeStatsTableProps {
  tagStatistics: TagStat[];
  activeTags: ActiveTagMeta[];
  chLabel: (id: string) => string;
  timePreset: TimePreset;
  bucketLabel: string;
  pointCount: number;
}

export default function EnvelopeStatsTable({
  tagStatistics,
  activeTags,
  chLabel,
  timePreset,
  bucketLabel,
  pointCount,
}: EnvelopeStatsTableProps): React.JSX.Element {
  const { t } = useI18n();
  const [sort, setSort] = useState<{ key: StatSortKey; dir: 'asc' | 'desc' } | null>(null);

  const sortedStats = useMemo(() => {
    if (!sort) return tagStatistics;
    return [...tagStatistics].sort((a, b) => {
      if (sort.key === 'name') {
        const cmp = a.name.localeCompare(b.name, undefined, { numeric: true });
        return sort.dir === 'asc' ? cmp : -cmp;
      }
      const av = Number.isNaN(a[sort.key]) ? -Infinity : a[sort.key];
      const bv = Number.isNaN(b[sort.key]) ? -Infinity : b[sort.key];
      return sort.dir === 'asc' ? av - bv : bv - av;
    });
  }, [tagStatistics, sort]);

  const toggleSort = (key: StatSortKey): void => {
    setSort((prev) => {
      if (!prev || prev.key !== key) return { key, dir: 'asc' };
      if (prev.dir === 'asc') return { key, dir: 'desc' };
      return null;
    });
  };

  const renderSortIcon = (key: StatSortKey): React.JSX.Element => {
    if (sort?.key !== key) return <ArrowUpDown className="w-3 h-3 opacity-45" />;
    return sort.dir === 'asc' ? <ArrowUp className="w-3 h-3 text-indigo-600 dark:text-indigo-400" /> : <ArrowDown className="w-3 h-3 text-indigo-600 dark:text-indigo-400" />;
  };

  return (
    <div className="bg-white dark:bg-slate-900 rounded-xl border border-slate-200 dark:border-slate-800 shadow-sm overflow-hidden">
      <div className="px-5 py-3.5 border-b border-slate-100 dark:border-slate-800 bg-slate-50 dark:bg-slate-800/50 flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <BarChart2 className="w-4 h-4 text-indigo-600 dark:text-indigo-400" />
          <h4 className="font-bold text-slate-800 dark:text-slate-100 text-sm">{t('hist.stats.title')}</h4>
        </div>
        <span className="text-xs text-slate-500 dark:text-slate-400 font-mono tabular-nums">
          {t('hist.stats.window', {
            preset: timePreset.toUpperCase(),
            bucket: bucketLabel,
            n: pointCount,
          })}
        </span>
      </div>

      <div className="overflow-x-auto">
        <table className="w-full min-w-[820px] text-left text-xs border-collapse">
          <thead>
            <tr className="border-b border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-800/60 font-bold text-slate-600 dark:text-slate-300">
              <th className="py-3 px-4">
                <button type="button" onClick={() => toggleSort('name')} className="inline-flex items-center gap-1 hover:text-slate-900 dark:hover:text-white">
                  {t('hist.stats.col.tag')} {renderSortIcon('name')}
                </button>
              </th>
              <th className="py-3 px-4">{t('hist.stats.col.channel')}</th>
              <th className="py-3 px-4">{t('hist.stats.col.unit')}</th>
              <th className="py-3 px-4 text-right">
                <button type="button" onClick={() => toggleSort('current')} className="inline-flex items-center gap-1 hover:text-slate-900 dark:hover:text-white">
                  {t('hist.stats.col.latest')} {renderSortIcon('current')}
                </button>
              </th>
              <th className="py-3 px-4 text-right">
                <button type="button" onClick={() => toggleSort('min')} className="inline-flex items-center gap-1 hover:text-slate-900 dark:hover:text-white">
                  {t('hist.stats.col.min')} {renderSortIcon('min')}
                </button>
              </th>
              <th className="py-3 px-4 text-right">
                <button type="button" onClick={() => toggleSort('max')} className="inline-flex items-center gap-1 hover:text-slate-900 dark:hover:text-white">
                  {t('hist.stats.col.max')} {renderSortIcon('max')}
                </button>
              </th>
              <th className="py-3 px-4 text-right">
                <button type="button" onClick={() => toggleSort('avg')} className="inline-flex items-center gap-1 hover:text-slate-900 dark:hover:text-white">
                  {t('hist.stats.col.avg')} {renderSortIcon('avg')}
                </button>
              </th>
              <th className="py-3 px-4 text-right">
                <button type="button" onClick={() => toggleSort('stdDev')} className="inline-flex items-center gap-1 hover:text-slate-900 dark:hover:text-white">
                  {t('hist.stats.col.std')} {renderSortIcon('stdDev')}
                </button>
              </th>
              <th className="py-3 px-4 text-right">{t('hist.stats.col.delta')}</th>
              <th className="py-3 px-4 text-center">{t('hist.stats.col.quality')}</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-slate-100 dark:divide-slate-800 text-slate-700 dark:text-slate-300">
            {sortedStats.map((stat) => {
              const tagMeta = activeTags.find((at) => at.id === stat.tagId);
              const hasMinMax = !Number.isNaN(stat.min) && !Number.isNaN(stat.max);
              const delta = hasMinMax ? Number((stat.max - stat.min).toFixed(2)) : NaN;
              const fmtVal = (v: number): string | number => {
                if (Number.isNaN(v)) return '—';
                return stat.isBool ? (v >= 0.5 ? 'true' : 'false') : v;
              };

              return (
                <tr key={stat.tagId} className="hover:bg-slate-50/80 dark:hover:bg-slate-800/50 transition-colors">
                  <td className="py-3 px-4 font-bold flex items-center gap-2">
                    <span className="w-2.5 h-2.5 rounded-full shrink-0" style={{ backgroundColor: stat.color }} />
                    <span className="font-mono text-slate-900 dark:text-slate-100">{stat.name}</span>
                  </td>
                  <td className="py-3 px-4 text-slate-600 dark:text-slate-300 text-xs">
                    {tagMeta ? chLabel(tagMeta.channel) : '—'}
                  </td>
                  <td className="py-3 px-4 font-bold text-slate-600 dark:text-slate-300 font-mono">
                    {stat.unit || '—'}
                  </td>
                  <td className={`py-3 px-4 text-right font-mono tabular-nums font-bold ${stat.quality === 'Bad' ? 'text-slate-400' : 'text-indigo-600 dark:text-indigo-400'}`}>
                    {fmtVal(stat.current)}
                  </td>
                  <td
                    className="py-3 px-4 text-right font-mono tabular-nums text-emerald-700 dark:text-emerald-400"
                    title={stat.outOfRange ? t('hist.range.cell', { range: stat.outOfRange }) : undefined}
                  >
                    {fmtVal(stat.min)}
                  </td>
                  <td className={`py-3 px-4 text-right font-mono tabular-nums ${stat.outOfRange ? 'text-amber-700 dark:text-amber-400 font-bold' : 'text-rose-700 dark:text-rose-400'}`}>
                    {stat.outOfRange && <AlertTriangle className="w-3 h-3 inline mr-1 -mt-0.5 text-amber-500" />}
                    {fmtVal(stat.max)}
                  </td>
                  <td className="py-3 px-4 text-right font-mono tabular-nums font-semibold text-slate-800 dark:text-slate-100">
                    {stat.isBool || Number.isNaN(stat.avg) ? '—' : stat.avg}
                  </td>
                  <td className="py-3 px-4 text-right font-mono tabular-nums text-slate-600 dark:text-slate-300">
                    {stat.isBool || Number.isNaN(stat.stdDev) ? '—' : `±${stat.stdDev}`}
                  </td>
                  <td className="py-3 px-4 text-right font-mono tabular-nums text-slate-700 dark:text-slate-300">
                    {Number.isNaN(delta) ? '—' : delta}
                  </td>
                  <td className="py-3 px-4 text-center">
                    {stat.quality === 'Good' ? (
                      <span className="inline-flex items-center gap-1 px-2 py-0.5 rounded-full text-[11px] font-bold bg-emerald-100 text-emerald-800 dark:bg-emerald-500/20 dark:text-emerald-300">
                        {t('hist.stats.good')}
                      </span>
                    ) : stat.quality === 'Uncertain' ? (
                      <span className="inline-flex items-center gap-1 px-2 py-0.5 rounded-full text-[11px] font-bold bg-amber-100 text-amber-800 dark:bg-amber-500/20 dark:text-amber-300">
                        {t('hist.stats.uncertain')}
                      </span>
                    ) : stat.quality === 'Bad' ? (
                      <span className="inline-flex items-center gap-1 px-2 py-0.5 rounded-full text-[11px] font-bold bg-rose-100 text-rose-800 dark:bg-rose-500/20 dark:text-rose-300">
                        {t('hist.stats.bad')}
                      </span>
                    ) : (
                      <span className="inline-flex items-center gap-1 px-2 py-0.5 rounded-full text-[11px] font-bold bg-slate-100 text-slate-600 dark:bg-slate-800 dark:text-slate-400">
                        {t('hist.stats.noData')}
                      </span>
                    )}
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
    </div>
  );
}
