import React, { useCallback, useEffect, useState } from 'react';
import { RefreshCw, Loader2, Table2, Layers, HardDrive, Clock, Check } from 'lucide-react';
import {
  fetchDatabaseSchema, updateDatabaseRetention,
  type DatabaseSchemaOverview, type DatabaseSink,
} from '../../api';
import { toast } from '../../components/Toast';
import { useI18n } from '../../i18n';
import { useAuth, ROLE_MIN_HINT } from '../../auth';

interface Props {
  sink: DatabaseSink;
}

function formatBytes(bytes?: number): string {
  if (!bytes || bytes <= 0) return '—';
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(2)} MB`;
}

export default function SinkSchemaTab({ sink }: Props): React.JSX.Element {
  const { t, lang } = useI18n();
  const { can } = useAuth();
  const canAdmin = can('admin');

  const [schema, setSchema] = useState<DatabaseSchemaOverview | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [keepDays, setKeepDays] = useState('365');
  const [savingRetention, setSavingRetention] = useState(false);

  const load = useCallback(async () => {
    setLoading(true);
    setError(null);
    try {
      const ov = await fetchDatabaseSchema(sink.id);
      setSchema(ov);
      if (ov.retentionDays && ov.retentionDays > 0) {
        setKeepDays(String(ov.retentionDays));
      }
    } catch (e) {
      setError(String((e as Error).message ?? e));
      setSchema(null);
    } finally {
      setLoading(false);
    }
  }, [sink.id]);

  useEffect(() => {
    void load();
  }, [load]);

  const applyRetention = async (): Promise<void> => {
    const days = Number(keepDays);
    if (!Number.isFinite(days) || days < 1) {
      toast(lang === 'zh' ? '留存天数须为 ≥ 1 的整数' : 'Retention days must be >= 1', false);
      return;
    }
    setSavingRetention(true);
    try {
      await updateDatabaseRetention(sink.id, Math.round(days));
      toast(lang === 'zh' ? `数据留存策略已更新为 ${Math.round(days)} 天` : `Retention updated to ${Math.round(days)} days`);
      await load();
    } catch (e) {
      toast(String((e as Error).message ?? e), false);
    } finally {
      setSavingRetention(false);
    }
  };

  return (
    <div className="space-y-5">
      <div className="flex items-center justify-between">
        <div className="text-xs font-bold text-slate-500 dark:text-slate-400 uppercase tracking-wider">{t('db.schema.tablesTitle')}</div>
        <button
          type="button"
          disabled={loading}
          onClick={() => void load()}
          className="inline-flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium rounded-md border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-700 dark:text-slate-200 hover:bg-slate-50 dark:hover:bg-slate-700"
        >
          <RefreshCw className={`w-3.5 h-3.5 ${loading ? 'animate-spin' : ''}`} />
          {t('db.refresh')}
        </button>
      </div>

      {loading && !schema ? (
        <div className="p-8 text-center text-xs text-slate-400 flex items-center justify-center gap-2">
          <Loader2 className="w-4 h-4 animate-spin text-indigo-500" />
          {t('db.schema.loading')}
        </div>
      ) : error ? (
        <div className="p-4 rounded-lg bg-rose-50 dark:bg-rose-950/40 border border-rose-200 dark:border-rose-800 text-xs text-rose-700 dark:text-rose-300 font-mono">
          {error}
        </div>
      ) : schema ? (
        <>
          <div className="grid grid-cols-2 sm:grid-cols-4 gap-3">
            <div className="p-3.5 rounded-lg border border-slate-200 dark:border-slate-700 bg-slate-50/70 dark:bg-slate-800/50">
              <div className="text-[11px] font-semibold text-slate-500 dark:text-slate-400 flex items-center gap-1">
                <HardDrive className="w-3 h-3" /> {lang === 'zh' ? '引擎版本' : 'Version'}
              </div>
              <div className="text-sm font-bold font-mono text-slate-800 dark:text-slate-100 mt-1 truncate" title={schema.version}>
                {schema.version || schema.engine}
              </div>
            </div>
            <div className="p-3.5 rounded-lg border border-slate-200 dark:border-slate-700 bg-slate-50/70 dark:bg-slate-800/50">
              <div className="text-[11px] font-semibold text-slate-500 dark:text-slate-400 flex items-center gap-1">
                <Table2 className="w-3 h-3" /> {lang === 'zh' ? '表数量' : 'Tables'}
              </div>
              <div className="text-sm font-bold font-mono text-slate-800 dark:text-slate-100 mt-1">
                {schema.tableCount}
                {schema.subtableCount ? ` (${schema.subtableCount} ${lang === 'zh' ? '子表' : 'sub'})` : ''}
              </div>
            </div>
            <div className="p-3.5 rounded-lg border border-slate-200 dark:border-slate-700 bg-slate-50/70 dark:bg-slate-800/50">
              <div className="text-[11px] font-semibold text-slate-500 dark:text-slate-400 flex items-center gap-1">
                <Clock className="w-3 h-3" /> {lang === 'zh' ? '留存周期' : 'Retention'}
              </div>
              <div className="text-sm font-bold font-mono text-indigo-600 dark:text-indigo-400 mt-1">
                {schema.retentionDays ? `${schema.retentionDays} ${lang === 'zh' ? '天' : 'd'}` : '—'}
              </div>
            </div>
            <div className="p-3.5 rounded-lg border border-slate-200 dark:border-slate-700 bg-slate-50/70 dark:bg-slate-800/50">
              <div className="text-[11px] font-semibold text-slate-500 dark:text-slate-400 flex items-center gap-1">
                <Layers className="w-3 h-3" /> {lang === 'zh' ? '磁盘体积' : 'Disk Size'}
              </div>
              <div className="text-sm font-bold font-mono text-slate-800 dark:text-slate-100 mt-1">
                {formatBytes(schema.sizeBytes)}
              </div>
            </div>
          </div>

          {schema.note && (
            <div className="text-xs text-slate-500 dark:text-slate-400 bg-slate-50 dark:bg-slate-800/40 px-3.5 py-2.5 rounded-lg border border-slate-200 dark:border-slate-800">
              {schema.note}
            </div>
          )}

          {sink.status.capabilities.retention && (
            <div className="flex flex-wrap items-end gap-3 p-4 rounded-lg border border-slate-200 dark:border-slate-800 bg-slate-50/60 dark:bg-slate-800/40">
              <div>
                <label className="block text-xs font-semibold text-slate-600 dark:text-slate-300 mb-1.5">
                  {t('db.schema.retentionLabel')}
                </label>
                <input
                  type="number"
                  min={1}
                  max={36500}
                  disabled={!canAdmin}
                  value={keepDays}
                  onChange={(e) => setKeepDays(e.target.value)}
                  className="w-36 px-3 py-1.5 border border-slate-300 dark:border-slate-700 rounded-md text-sm font-mono bg-white dark:bg-slate-900 text-slate-900 dark:text-slate-100 disabled:opacity-60"
                />
              </div>
              <button
                type="button"
                disabled={savingRetention || !canAdmin}
                title={!canAdmin ? ROLE_MIN_HINT.admin : undefined}
                onClick={() => void applyRetention()}
                className="inline-flex items-center gap-1.5 px-3.5 py-2 text-xs font-semibold rounded-md bg-indigo-600 text-white hover:bg-indigo-700 disabled:opacity-40 disabled:cursor-not-allowed"
              >
                {savingRetention ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Check className="w-3.5 h-3.5" />}
                {t('db.action.applyRetention')}
              </button>
            </div>
          )}

          <div className="border border-slate-200 dark:border-slate-800 rounded-lg overflow-x-auto">
            {schema.tables.length === 0 ? (
              <div className="p-8 text-center text-xs text-slate-400">{t('db.schema.empty')}</div>
            ) : (
              <table className="w-full text-left text-xs">
                <thead className="bg-slate-50 dark:bg-slate-800/60 border-b border-slate-200 dark:border-slate-800 text-[11px] uppercase font-bold text-slate-500 dark:text-slate-400">
                  <tr>
                    <th className="px-4 py-2.5">{lang === 'zh' ? '名称' : 'Name'}</th>
                    <th className="px-4 py-2.5">{lang === 'zh' ? '类型' : 'Kind'}</th>
                    <th className="px-4 py-2.5 text-right">{lang === 'zh' ? '记录 / 子表数' : 'Rows / Subtables'}</th>
                    <th className="px-4 py-2.5">{lang === 'zh' ? '说明' : 'Notes'}</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-slate-100 dark:divide-slate-800">
                  {schema.tables.map((tbl) => (
                    <tr key={`${tbl.kind}-${tbl.name}`} className="hover:bg-slate-50 dark:hover:bg-slate-800/40">
                      <td className="px-4 py-2.5 font-mono font-semibold text-slate-800 dark:text-slate-100">{tbl.name}</td>
                      <td className="px-4 py-2.5">
                        <span className="px-2 py-0.5 rounded-full text-[10px] font-semibold bg-slate-100 dark:bg-slate-800 text-slate-600 dark:text-slate-300">
                          {tbl.kind}
                        </span>
                      </td>
                      <td className="px-4 py-2.5 text-right font-mono text-slate-700 dark:text-slate-300">
                        {tbl.kind === 'stable'
                          ? `${tbl.subtables ?? 0} ${lang === 'zh' ? '子表' : 'subtables'}`
                          : tbl.rows.toLocaleString()}
                      </td>
                      <td className="px-4 py-2.5 text-slate-500 dark:text-slate-400">{tbl.extra || '—'}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
          </div>
        </>
      ) : null}
    </div>
  );
}
