import React, { useEffect, useState } from 'react';
import { Database, Plus, Save, Trash2, Loader2, Zap, X } from 'lucide-react';
import {
  fetchStorageTasks, createStorageTask, updateStorageTask, deleteStorageTask,
  fetchStorageTaskStats, fetchGatewayTags, fetchDatabases, fetchDatabaseDrivers,
  type StorageTask, type StorageTaskRuntime, type GatewayTag, type DatabaseSink, type DatabaseDriverDescriptor,
} from '../api';
import { toast } from '../components/Toast';
import { confirmDialog } from '../components/confirm';
import { useI18n } from '../i18n';
import { useAuth, ROLE_MIN_HINT } from '../auth';

/** 存储规则（PRD M4）：存储任务 CRUD + 触发器（周期/死区/边沿/条件表达式），新建先本地草稿后保存生效。 */

const emptyTask = (name: string): StorageTask => ({
  id: '',
  name,
  enabled: true,
  tableName: 'task_new',
  trigger: { mode: 'cycle', intervalMs: 5000 },
  mappings: [],
});

export default function DataStorage() {
  const { t, lang } = useI18n();
  const { can } = useAuth();
  const canEdit = can('engineer');
  const [tasks, setTasks] = useState<StorageTask[]>([]);
  const [taskStats, setTaskStats] = useState<Record<string, StorageTaskRuntime>>({});
  const [tags, setTags] = useState<GatewayTag[]>([]);
  const [sinks, setSinks] = useState<DatabaseSink[]>([]);
  const [drivers, setDrivers] = useState<DatabaseDriverDescriptor[]>([]);
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const [isNewDraft, setIsNewDraft] = useState(false);
  const [draft, setDraft] = useState<StorageTask | null>(null);
  const [intervalText, setIntervalText] = useState('5000');
  const [deadbandText, setDeadbandText] = useState('0.5');
  const [busy, setBusy] = useState(false);

  const syncNumericTexts = (task: StorageTask | null): void => {
    setIntervalText(String(task?.trigger.intervalMs ?? 5000));
    setDeadbandText(String(task?.trigger.deadband ?? 0.5));
  };

  const load = async (preferId?: string): Promise<void> => {
    const [list, tg, dbRes, drvList] = await Promise.all([
      fetchStorageTasks(),
      fetchGatewayTags(),
      fetchDatabases().catch(() => ({ ok: true, sinks: [] as DatabaseSink[], summary: null })),
      fetchDatabaseDrivers().catch(() => [] as DatabaseDriverDescriptor[]),
    ]);
    setTasks(list);
    setTags(tg);
    setSinks((dbRes.sinks ?? []).filter((s) => s.status.capabilities.snapshots));
    setDrivers(drvList);
    setSelectedId((prev) => {
      const target = preferId ?? prev;
      return target && list.some((x) => x.id === target) ? target : list[0]?.id ?? null;
    });
  };

  useEffect(() => {
    void load().catch((e) => toast(String((e as Error).message ?? e), false));
  }, []);

  // FR-M4-06 运行状态轮询（3s）
  useEffect(() => {
    const poll = (): void => { fetchStorageTaskStats().then(setTaskStats).catch(() => undefined); };
    poll();
    const timer = setInterval(poll, 3000);
    return () => clearInterval(timer);
  }, []);

  useEffect(() => {
    if (isNewDraft) return;
    const found = tasks.find((x) => x.id === selectedId) ?? null;
    const copy = found ? (JSON.parse(JSON.stringify(found)) as StorageTask) : null;
    setDraft(copy);
    syncNumericTexts(copy);
  }, [selectedId, tasks, isNewDraft]);

  const selected = isNewDraft ? null : (tasks.find((x) => x.id === selectedId) ?? null);

  const startNewDraft = (): void => {
    const fresh = emptyTask(t('stor.defaultTaskName'));
    setIsNewDraft(true);
    setSelectedId(null);
    setDraft(fresh);
    syncNumericTexts(fresh);
  };

  const cancelNewDraft = (): void => {
    setIsNewDraft(false);
    setSelectedId(tasks[0]?.id ?? null);
  };

  const save = async (): Promise<void> => {
    if (!draft) return;
    if (!draft.name.trim() || !draft.tableName.trim()) {
      toast('请填写任务名称与目标表名', false);
      return;
    }
    const payload: StorageTask = JSON.parse(JSON.stringify(draft)) as StorageTask;
    if (payload.trigger.mode === 'cycle') {
      const ms = Number(intervalText);
      if (!Number.isFinite(ms) || ms < 200) {
        toast('采集周期须为 ≥ 200 的有效数字', false);
        return;
      }
      payload.trigger = { mode: 'cycle', intervalMs: Math.round(ms) };
    } else if (payload.trigger.mode === 'deadband') {
      const db = Number(deadbandText);
      if (!Number.isFinite(db) || db < 0) {
        toast('死区阈值须为 ≥ 0 的有效数字', false);
        return;
      }
      payload.trigger = { mode: 'deadband', tagId: payload.trigger.tagId ?? tags[0]?.id ?? '', deadband: db };
    }
    setBusy(true);
    try {
      if (selected) {
        await updateStorageTask(payload.id, payload);
        await load(payload.id);
      } else {
        const { id: _ignored, ...rest } = payload;
        const created = await createStorageTask(rest);
        setIsNewDraft(false);
        await load(created.id);
      }
      toast(t('stor.toastSaved'));
    } catch (e) {
      toast(String((e as Error).message ?? e), false);
    } finally {
      setBusy(false);
    }
  };

  const remove = async (): Promise<void> => {
    if (isNewDraft) {
      cancelNewDraft();
      return;
    }
    if (!selected) return;
    if (!(await confirmDialog({ title: t('stor.confirmDelete', { name: selected.name }), danger: true }))) return;
    try {
      await deleteStorageTask(selected.id);
      await load();
      toast(t('stor.toastDeleted'));
    } catch (e) {
      toast(String((e as Error).message ?? e), false);
    }
  };

  return (
    <div className="space-y-6">
      <div className="flex justify-between items-center">
        <div>
          <h2 className="text-lg font-bold text-slate-800">{t('stor.title')}</h2>
          <p className="text-sm text-slate-500 mt-1">{t('stor.subtitle')}</p>
        </div>
        <button
          onClick={startNewDraft}
          disabled={!canEdit}
          title={!canEdit ? ROLE_MIN_HINT.engineer : undefined}
          className="flex items-center px-4 py-2 bg-indigo-600 text-white text-sm font-medium rounded-md hover:bg-indigo-700 disabled:opacity-40 disabled:cursor-not-allowed"
        >
          <Plus className="w-4 h-4 mr-2" /> {t('stor.newTask')}
        </button>
      </div>

      <div className="grid grid-cols-1 lg:grid-cols-12 gap-6">
        <div className="lg:col-span-4 bg-white rounded-xl border border-slate-200 shadow-sm overflow-hidden">
          <div className="p-4 border-b border-slate-100 bg-slate-50/70 flex items-center justify-between">
            <span className="font-bold text-slate-800 text-sm flex items-center gap-1.5">
              <Database className="w-4 h-4 text-indigo-600" /> {t('stor.taskCount', { n: tasks.length })}
            </span>
            {isNewDraft && (
              <span className="px-2 py-0.5 rounded-full bg-amber-100 text-amber-800 text-[10px] font-bold">新建草稿</span>
            )}
          </div>
          <div className="divide-y divide-slate-100">
            {tasks.map((task) => (
              <button
                key={task.id}
                onClick={() => { setIsNewDraft(false); setSelectedId(task.id); }}
                className={`w-full text-left p-3.5 transition-colors ${!isNewDraft && task.id === selectedId ? 'bg-indigo-50/50 border-l-2 border-indigo-500' : 'hover:bg-slate-50 border-l-2 border-transparent'}`}
              >
                <div className="flex items-center justify-between">
                  <span className="font-bold text-xs text-slate-800">{task.name}</span>
                  <span className={`w-2 h-2 rounded-full ${task.enabled ? 'bg-green-500' : 'bg-slate-300'}`} />
                </div>
                <div className="text-[10px] font-mono text-slate-400 mt-1">
                  {task.tableName} · {task.trigger.mode === 'cycle' ? t('stor.triggerCycle', { ms: task.trigger.intervalMs }) : task.trigger.mode === 'deadband' ? t('stor.triggerDeadband', { db: task.trigger.deadband }) : task.trigger.mode === 'edge' ? t('stor.triggerEdge', { edge: task.trigger.edge }) : t('stor.triggerExpression', { expr: task.trigger.expression ?? '' })}
                </div>
                {task.targetSinkIds && task.targetSinkIds.length > 0 && (
                  <div className="flex flex-wrap gap-1 mt-1">
                    {task.targetSinkIds.map((sid) => {
                      const matched = sinks.find((s) => s.id === sid);
                      return (
                        <span key={sid} className="px-1.5 py-0.5 rounded bg-indigo-50 dark:bg-indigo-950/60 text-indigo-700 dark:text-indigo-300 text-[9px] font-semibold">
                          → {matched?.name ?? sid}
                        </span>
                      );
                    })}
                  </div>
                )}
                {(() => {
                  const rs = taskStats[task.id];
                  if (!rs) return <div className="text-[10px] font-mono text-slate-300 mt-0.5">{t('stor.runNever')}</div>;
                  return (
                    <div className="text-[10px] font-mono mt-0.5 flex items-center gap-2 flex-wrap">
                      <span className="text-slate-500">{t('stor.runWrites', { n: rs.writes })}</span>
                      {rs.ratePerMin > 0 && <span className="text-indigo-600">{t('stor.runRate', { n: rs.ratePerMin })}</span>}
                      <span className="text-slate-400">
                        {rs.lastWriteAt ? t('stor.runLast', { time: new Date(rs.lastWriteAt).toLocaleTimeString() }) : t('stor.runNever')}
                      </span>
                      {rs.errors > 0 && (
                        <span className="text-rose-600 font-bold" title={rs.lastError}>{t('stor.runErrors', { n: rs.errors })}</span>
                      )}
                    </div>
                  );
                })()}
              </button>
            ))}
            {tasks.length === 0 && !isNewDraft && <div className="p-6 text-center text-slate-400 text-xs">{t('stor.emptyTasks')}</div>}
          </div>
        </div>

        <div className="lg:col-span-8 bg-white rounded-xl border border-slate-200 shadow-sm overflow-hidden">
          {!draft ? (
            <div className="p-12 text-center text-slate-400 text-sm">{t('stor.selectPrompt')}</div>
          ) : (
            <div className="p-6 space-y-5">
              <div className="flex items-center justify-between gap-2 flex-wrap">
                <div className="flex items-center gap-2">
                  <input
                    value={draft.name}
                    disabled={!canEdit}
                    onChange={(e) => setDraft({ ...draft, name: e.target.value })}
                    className="font-bold text-slate-900 bg-transparent border-b border-transparent hover:border-slate-300 focus:border-indigo-500 focus:outline-none text-base w-64 disabled:opacity-70"
                  />
                  {isNewDraft && (
                    <span className="px-2 py-0.5 rounded bg-amber-50 border border-amber-200 text-amber-700 text-[10px] font-bold">
                      未保存
                    </span>
                  )}
                </div>
                <div className="flex items-center gap-2">
                  <button
                    onClick={() => setDraft({ ...draft, enabled: !draft.enabled })}
                    disabled={!canEdit}
                    title={!canEdit ? ROLE_MIN_HINT.engineer : undefined}
                    className={`px-2.5 py-1 rounded-md text-xs font-bold border disabled:opacity-40 disabled:cursor-not-allowed ${draft.enabled ? 'bg-emerald-50 text-emerald-700 border-emerald-300' : 'bg-slate-100 text-slate-500 border-slate-200'}`}
                  >
                    {draft.enabled ? t('stor.enabled') : t('stor.disabled')}
                  </button>
                  {isNewDraft ? (
                    <button onClick={cancelNewDraft} className="p-2 text-slate-400 hover:text-slate-600 hover:bg-slate-100 rounded-md" title="取消新建">
                      <X className="w-4 h-4" />
                    </button>
                  ) : (
                    <button
                      onClick={() => void remove()}
                      disabled={!canEdit}
                      title={!canEdit ? ROLE_MIN_HINT.engineer : '删除任务'}
                      className="p-2 text-slate-400 hover:text-red-600 hover:bg-red-50 rounded-md disabled:opacity-40 disabled:cursor-not-allowed"
                    >
                      <Trash2 className="w-4 h-4" />
                    </button>
                  )}
                  <button
                    onClick={() => void save()}
                    disabled={busy || !canEdit}
                    title={!canEdit ? ROLE_MIN_HINT.engineer : undefined}
                    className="flex items-center px-3.5 py-1.5 bg-indigo-600 text-white text-xs font-bold rounded-md hover:bg-indigo-700 disabled:opacity-40 disabled:cursor-not-allowed"
                  >
                    {busy ? <Loader2 className="w-3.5 h-3.5 mr-1.5 animate-spin" /> : <Save className="w-3.5 h-3.5 mr-1.5" />} {t('stor.saveApply')}
                  </button>
                </div>
              </div>

              <div className="grid grid-cols-2 gap-4">
                <div>
                  <label className="block text-xs font-semibold text-slate-600 mb-1.5">
                    {(() => {
                      const ids = draft.targetSinkIds ?? (draft.targetSinkId ? [draft.targetSinkId] : []);
                      if (ids.length === 1) {
                        const sk = sinks.find((s) => s.id === ids[0]);
                        const drv = sk ? drivers.find((d) => d.kind === sk.driver) : undefined;
                        if (drv) return lang === 'zh' ? drv.targetLabel : drv.targetLabelEn;
                      } else if (ids.length > 1) {
                        return lang === 'zh' ? `目标表 / Measurement / 序列名（多库双写 ×${ids.length}）` : `Target Table / Measurement (Dual-Write ×${ids.length})`;
                      }
                      return t('stor.tableNameLabel');
                    })()}
                  </label>
                  <input value={draft.tableName} disabled={!canEdit} onChange={(e) => setDraft({ ...draft, tableName: e.target.value })} className="w-full px-3 py-2 border border-slate-300 rounded-md text-sm font-mono disabled:bg-slate-50" />
                </div>
                <div>
                  <label className="block text-xs font-semibold text-slate-600 mb-1.5">{t('stor.triggerMode')}</label>
                  <select
                    value={draft.trigger.mode}
                    disabled={!canEdit}
                    onChange={(e) => {
                      const mode = e.target.value as StorageTask['trigger']['mode'];
                      const trigger =
                        mode === 'cycle' ? { mode, intervalMs: 5000 } :
                        mode === 'deadband' ? { mode, tagId: tags[0]?.id ?? '', deadband: 0.5 } :
                        mode === 'edge' ? { mode, tagId: tags[0]?.id ?? '', edge: 'rising' as const } :
                        { mode, expression: tags[0] ? `${tags[0].name} > 0` : '' };
                      setDraft({ ...draft, trigger });
                      if (mode === 'cycle') setIntervalText('5000');
                      if (mode === 'deadband') setDeadbandText('0.5');
                    }}
                    className="w-full px-3 py-2 border border-slate-300 rounded-md text-sm font-medium bg-slate-50 disabled:opacity-60"
                  >
                    <option value="cycle">{t('stor.modeCycle')}</option>
                    <option value="deadband">{t('stor.modeDeadband')}</option>
                    <option value="edge">{t('stor.modeEdge')}</option>
                    <option value="expression">{t('stor.modeExpression')}</option>
                  </select>
                </div>
              </div>

              {/* 目标数据源绑定（支持单选或多选双写） */}
              <div>
                <label className="block text-xs font-semibold text-slate-600 mb-1.5">{t('stor.targetSinks')}</label>
                <div className="flex flex-wrap items-center gap-2">
                  <button
                    type="button"
                    disabled={!canEdit}
                    onClick={() => setDraft({ ...draft, targetSinkIds: [], targetSinkId: undefined })}
                    className={`px-2.5 py-1.5 rounded-md text-xs font-medium border transition-colors disabled:opacity-50 ${
                      !draft.targetSinkIds || draft.targetSinkIds.length === 0
                        ? 'bg-indigo-600 text-white border-indigo-600'
                        : 'bg-slate-50 text-slate-600 border-slate-200 hover:bg-slate-100'
                    }`}
                  >
                    {t('stor.targetSinksAuto')}
                  </button>
                  {sinks.map((sk) => {
                    const currentIds = draft.targetSinkIds ?? (draft.targetSinkId ? [draft.targetSinkId] : []);
                    const active = currentIds.includes(sk.id);
                    return (
                      <button
                        key={sk.id}
                        type="button"
                        disabled={!canEdit}
                        onClick={() => {
                          const next = active ? currentIds.filter((id) => id !== sk.id) : [...currentIds, sk.id];
                          setDraft({ ...draft, targetSinkIds: next, targetSinkId: undefined });
                        }}
                        className={`inline-flex items-center gap-1.5 px-2.5 py-1.5 rounded-md text-xs font-medium border transition-colors disabled:opacity-50 ${
                          active
                            ? 'bg-indigo-50 text-indigo-700 border-indigo-400 font-semibold'
                            : 'bg-white text-slate-600 border-slate-200 hover:bg-slate-50'
                        }`}
                      >
                        <span className={`w-1.5 h-1.5 rounded-full ${sk.status.state === 'online' ? 'bg-emerald-500' : 'bg-slate-400'}`} />
                        <span>{sk.name}</span>
                        <span className="text-[10px] opacity-70 font-mono">({sk.driver})</span>
                      </button>
                    );
                  })}
                </div>
              </div>

              {draft.trigger.mode === 'cycle' && (
                <div>
                  <label className="block text-xs font-semibold text-slate-600 mb-1.5">{t('stor.intervalLabel')}</label>
                  <input
                    type="text"
                    inputMode="numeric"
                    disabled={!canEdit}
                    value={intervalText}
                    onChange={(e) => setIntervalText(e.target.value)}
                    onBlur={() => {
                      const n = Number(intervalText);
                      if (Number.isFinite(n) && n >= 200) {
                        const clamped = Math.round(n);
                        setIntervalText(String(clamped));
                        setDraft({ ...draft, trigger: { mode: 'cycle', intervalMs: clamped } });
                      }
                    }}
                    className="w-40 px-3 py-2 border border-slate-300 rounded-md text-sm font-mono disabled:bg-slate-50"
                  />
                </div>
              )}
              {draft.trigger.mode === 'deadband' && (
                <div className="grid grid-cols-2 gap-4">
                  <div>
                    <label className="block text-xs font-semibold text-slate-600 mb-1.5">{t('stor.monitorTag')}</label>
                    <select disabled={!canEdit} value={draft.trigger.tagId ?? ''} onChange={(e) => setDraft({ ...draft, trigger: { mode: 'deadband', tagId: e.target.value, deadband: Number(deadbandText) || 0.5 } })} className="w-full px-3 py-2 border border-slate-300 rounded-md text-sm disabled:bg-slate-50">
                      {tags.map((tg) => <option key={tg.id} value={tg.id}>{tg.name}</option>)}
                    </select>
                  </div>
                  <div>
                    <label className="block text-xs font-semibold text-slate-600 mb-1.5">{t('stor.deadbandLabel')}</label>
                    <input
                      type="text"
                      inputMode="decimal"
                      disabled={!canEdit}
                      value={deadbandText}
                      onChange={(e) => setDeadbandText(e.target.value)}
                      onBlur={() => {
                        const n = Number(deadbandText);
                        if (Number.isFinite(n) && n >= 0) {
                          setDraft({ ...draft, trigger: { mode: 'deadband', tagId: draft.trigger.tagId ?? tags[0]?.id ?? '', deadband: n } });
                        }
                      }}
                      className="w-full px-3 py-2 border border-slate-300 rounded-md text-sm font-mono disabled:bg-slate-50"
                    />
                  </div>
                </div>
              )}
              {draft.trigger.mode === 'edge' && (
                <div className="grid grid-cols-2 gap-4">
                  <div>
                    <label className="block text-xs font-semibold text-slate-600 mb-1.5">{t('stor.monitorTagBool')}</label>
                    <select disabled={!canEdit} value={draft.trigger.tagId ?? ''} onChange={(e) => setDraft({ ...draft, trigger: { mode: 'edge', tagId: e.target.value, edge: draft.trigger.edge ?? 'rising' } })} className="w-full px-3 py-2 border border-slate-300 rounded-md text-sm disabled:bg-slate-50">
                      {tags.map((tg) => <option key={tg.id} value={tg.id}>{tg.name}</option>)}
                    </select>
                  </div>
                  <div>
                    <label className="block text-xs font-semibold text-slate-600 mb-1.5">{t('stor.edgeLabel')}</label>
                    <select disabled={!canEdit} value={draft.trigger.edge ?? 'rising'} onChange={(e) => setDraft({ ...draft, trigger: { mode: 'edge', tagId: draft.trigger.tagId ?? tags[0]?.id ?? '', edge: e.target.value as 'rising' | 'falling' } })} className="w-full px-3 py-2 border border-slate-300 rounded-md text-sm font-medium disabled:bg-slate-50">
                      <option value="rising">{t('stor.edgeRising')}</option>
                      <option value="falling">{t('stor.edgeFalling')}</option>
                    </select>
                  </div>
                </div>
              )}

              {draft.trigger.mode === 'expression' && (
                <div>
                  <label className="block text-xs font-semibold text-slate-600 mb-1.5">{t('stor.expressionLabel')}</label>
                  <input
                    disabled={!canEdit}
                    value={draft.trigger.expression ?? ''}
                    onChange={(e) => setDraft({ ...draft, trigger: { mode: 'expression', expression: e.target.value } })}
                    placeholder={tags[0] ? `${tags[0].name} > 80 && ${tags[1]?.name ?? tags[0].name} == true` : 'tag_a > 80'}
                    className="w-full px-3 py-2 border border-slate-300 rounded-md text-sm font-mono disabled:bg-slate-50"
                  />
                  <p className="text-[11px] text-slate-400 mt-1.5 leading-relaxed">{t('stor.expressionHint')}</p>
                </div>
              )}

              <div className="pt-2 border-t border-slate-100">
                <div className="flex items-center justify-between mb-2">
                  <h4 className="text-xs font-bold text-slate-400 uppercase tracking-wider flex items-center gap-1.5">
                    <Zap className="w-3.5 h-3.5" /> {t('stor.mappingTitle')}
                  </h4>
                  <button
                    disabled={!canEdit}
                    title={!canEdit ? ROLE_MIN_HINT.engineer : undefined}
                    onClick={() => setDraft({ ...draft, mappings: [...draft.mappings, { column: `col${draft.mappings.length + 1}`, tagId: tags[0]?.id ?? '' }] })}
                    className="text-[11px] font-bold text-indigo-600 hover:text-indigo-800 flex items-center gap-1 disabled:opacity-40 disabled:cursor-not-allowed"
                  >
                    <Plus className="w-3 h-3" /> {t('stor.addColumn')}
                  </button>
                </div>
                <div className="space-y-2">
                  {draft.mappings.map((m, i) => (
                    <div key={i} className="flex items-center gap-2">
                      <input
                        disabled={!canEdit}
                        value={m.column}
                        onChange={(e) => {
                          const mappings = [...draft.mappings];
                          mappings[i] = { ...m, column: e.target.value };
                          setDraft({ ...draft, mappings });
                        }}
                        className="w-40 px-2 py-1.5 border border-slate-300 rounded-md text-xs font-mono disabled:bg-slate-50"
                      />
                      <span className="text-slate-400 text-xs">←</span>
                      <select
                        disabled={!canEdit}
                        value={m.tagId}
                        onChange={(e) => {
                          const mappings = [...draft.mappings];
                          mappings[i] = { ...m, tagId: e.target.value };
                          setDraft({ ...draft, mappings });
                        }}
                        className="flex-1 px-2 py-1.5 border border-slate-300 rounded-md text-xs disabled:bg-slate-50"
                      >
                        {tags.map((tg) => <option key={tg.id} value={tg.id}>{tg.name}</option>)}
                      </select>
                      <button
                        disabled={!canEdit}
                        onClick={() => setDraft({ ...draft, mappings: draft.mappings.filter((_, k) => k !== i) })}
                        className="p-1 text-slate-400 hover:text-red-600 disabled:opacity-40 disabled:cursor-not-allowed"
                      >
                        <Trash2 className="w-3.5 h-3.5" />
                      </button>
                    </div>
                  ))}
                  {draft.mappings.length === 0 && <div className="text-xs text-slate-400 py-2">{t('stor.noMappings')}</div>}
                </div>
              </div>
            </div>
          )}
        </div>
      </div>
    </div>
  );
}
