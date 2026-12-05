import React, { useEffect, useMemo, useRef, useState } from 'react';
import { Plus, Save, Trash2, Loader2, Play, Search, ChevronDown } from 'lucide-react';
import {
  fetchScripts, createScript, updateScript, deleteScript, runScript, fetchConfig,
  type GatewayChannel, type GatewayScript, type GatewayTag,
} from '../api';
import { toast } from '../components/Toast';
import { confirmDialog } from '../components/confirm';
import CodeEditor, { type ScriptTagHint } from '../components/CodeEditor';
import { useI18n } from '../i18n';
import { useAuth, ROLE_MIN_HINT } from '../auth';

/**
 * 边缘脚本（决策 D5：JS 沙箱 + CodeMirror 6）：
 * 脚本 CRUD + 触发配置（含可搜索位号选择器）+ 语法高亮/自动补全 + 手动运行与输出台。
 * 沙箱 API：Read('通道.位号') / Write('通道.位号', 值) / log(...)
 */

export default function Scripts() {
  const { can } = useAuth();
  const canEdit = can('engineer');
  const canRun = can('operator');
  const [scripts, setScripts] = useState<GatewayScript[]>([]);
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const [draft, setDraft] = useState<GatewayScript | null>(null);
  const [intervalText, setIntervalText] = useState('2000');
  const [busy, setBusy] = useState(false);
  const [outputs, setOutputs] = useState<string[]>([]);
  const [running, setRunning] = useState(false);
  const [channels, setChannels] = useState<GatewayChannel[]>([]);
  const [tags, setTags] = useState<GatewayTag[]>([]);
  const [tagDropdownOpen, setTagDropdownOpen] = useState(false);
  const [tagQuery, setTagQuery] = useState('');
  const tagPickerRef = useRef<HTMLDivElement | null>(null);
  const loadedDraftIdRef = useRef<string | null>(null);
  const { t } = useI18n();

  const load = async (keepSelection = true, syncDraft = false): Promise<GatewayScript[]> => {
    const list = await fetchScripts();
    setScripts(list);
    setSelectedId((prev) => (keepSelection && prev && list.some((s) => s.id === prev) ? prev : list[0]?.id ?? null));
    if (syncDraft) {
      loadedDraftIdRef.current = null;
    }
    return list;
  };

  useEffect(() => {
    void load(true, true).catch((e) => toast(String((e as Error).message ?? e), false));
    void fetchConfig()
      .then((cfg) => {
        setChannels(cfg.channels ?? []);
        setTags(cfg.tags ?? []);
      })
      .catch(() => {});
  }, []);

  // FR-M8-06 运行状态轮询（3s）：仅更新运行统计与输出台，绝不重置选中项或覆盖未保存的编辑器草稿
  useEffect(() => {
    const timer = setInterval(() => { void load(true, false).catch(() => undefined); }, 3000);
    return () => clearInterval(timer);
  }, []);

  // 点击外部关闭位号下拉框
  useEffect(() => {
    if (!tagDropdownOpen) return;
    const onDocClick = (e: MouseEvent): void => {
      if (tagPickerRef.current && !tagPickerRef.current.contains(e.target as Node)) {
        setTagDropdownOpen(false);
      }
    };
    document.addEventListener('mousedown', onDocClick);
    return () => document.removeEventListener('mousedown', onDocClick);
  }, [tagDropdownOpen]);

  // 仅当切换选中脚本或显式保存/新建后同步草稿；后台轮询只刷新输出台
  useEffect(() => {
    const s = scripts.find((x) => x.id === selectedId) ?? null;
    setOutputs(s?.output ?? []);
    if (!s) {
      loadedDraftIdRef.current = null;
      setDraft(null);
      return;
    }
    if (loadedDraftIdRef.current !== s.id) {
      loadedDraftIdRef.current = s.id;
      const copy = JSON.parse(JSON.stringify(s)) as GatewayScript;
      setDraft(copy);
      setIntervalText(String(copy.trigger.intervalMs ?? 2000));
    }
  }, [selectedId, scripts]);

  const channelNameById = useMemo(() => {
    const map = new Map<string, string>();
    for (const ch of channels) map.set(ch.id, ch.name);
    return map;
  }, [channels]);

  const tagHints = useMemo<ScriptTagHint[]>(
    () =>
      tags.map((tag) => ({
        id: tag.id,
        name: tag.name,
        channelName: channelNameById.get(tag.channelId) ?? tag.channelId,
        dataType: tag.dataType,
        unit: tag.unit,
      })),
    [tags, channelNameById],
  );

  const filteredTriggerTags = useMemo(() => {
    const q = tagQuery.trim().toLowerCase();
    if (!q) return tagHints.slice(0, 60);
    return tagHints
      .filter((item) => item.name.toLowerCase().includes(q) || item.channelName.toLowerCase().includes(q) || item.id.toLowerCase().includes(q))
      .slice(0, 60);
  }, [tagHints, tagQuery]);

  const selected = scripts.find((x) => x.id === selectedId) ?? null;

  const selectedTriggerTagLabel = useMemo(() => {
    const id = draft?.trigger.tagId;
    if (!id) return '';
    const match = tagHints.find((item) => item.id === id || item.name === id);
    return match ? `${match.name} (${match.channelName})` : id;
  }, [draft?.trigger.tagId, tagHints]);

  const save = async (): Promise<boolean> => {
    if (!draft || !canEdit) return false;
    const payload: GatewayScript = JSON.parse(JSON.stringify(draft)) as GatewayScript;
    if (payload.trigger.type === 'interval') {
      const ms = Number(intervalText);
      if (!Number.isFinite(ms) || ms < 500) {
        toast('定时触发间隔须为 ≥ 500ms 的有效数字', false);
        return false;
      }
      payload.trigger = { type: 'interval', intervalMs: Math.round(ms) };
    }
    setBusy(true);
    try {
      if (selected) await updateScript(payload.id, payload);
      else await createScript(payload);
      await load(true, true);
      toast(t('scr.toastSaved'));
      return true;
    } catch (e) {
      toast(String((e as Error).message ?? e), false);
      return false;
    } finally {
      setBusy(false);
    }
  };

  const remove = async (): Promise<void> => {
    if (!selected || !canEdit) return;
    if (!(await confirmDialog({ title: t('scr.confirmDelete', { name: selected.name }), danger: true }))) return;
    try {
      await deleteScript(selected.id);
      await load(false, true);
      toast(t('scr.toastDeleted'));
    } catch (e) {
      toast(String((e as Error).message ?? e), false);
    }
  };

  const run = async (): Promise<void> => {
    if (!draft || !canRun) return;
    // 若具备编辑权限且有本地改动，先保存再运行，保证执行的是编辑器最新内容
    if (canEdit) {
      const ok = await save();
      if (!ok) return;
    }
    setRunning(true);
    try {
      const result = await runScript(draft.id);
      setOutputs(result.outputs ?? []);
      toast(result.ok ? t('scr.toastRunOk') : t('scr.toastRunFail', { error: result.error ?? '' }), result.ok);
    } catch (e) {
      toast(String((e as Error).message ?? e), false);
    } finally {
      setRunning(false);
    }
  };

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap justify-between items-start sm:items-center gap-3">
        <div>
          <h2 className="text-lg font-bold text-slate-800 dark:text-slate-100">{t('scr.title')}</h2>
          <p className="text-sm text-slate-500 dark:text-slate-400 mt-1">
            {t('scr.sandboxApi')}<code className="font-mono text-indigo-600 dark:text-indigo-400">Read('通道.位号')</code>{t('scr.apiSep')}
            <code className="font-mono text-indigo-600 dark:text-indigo-400">Write('通道.位号', 值)</code>{t('scr.apiSep')}
            <code className="font-mono text-indigo-600 dark:text-indigo-400">log(...)</code>{t('scr.sandboxNote')}
          </p>
        </div>
        <button
          type="button"
          disabled={!canEdit}
          title={!canEdit ? ROLE_MIN_HINT.engineer : undefined}
          onClick={() => {
            void createScript({
              name: t('scr.newScriptName', { n: Date.now() % 10000 }),
              description: '',
              code: "log('hello');\n",
              trigger: { type: 'manual' },
              enabled: false,
            })
              .then((s) => load(true, true).then(() => setSelectedId(s.id)))
              .catch((e) => toast(String((e as Error).message ?? e), false));
          }}
          className="flex items-center px-4 py-2 bg-indigo-600 text-white text-sm font-medium rounded-md hover:bg-indigo-700 disabled:opacity-40 disabled:cursor-not-allowed whitespace-nowrap"
        >
          <Plus className="w-4 h-4 mr-2" /> {t('scr.newScript')}
        </button>
      </div>

      <div className="grid grid-cols-1 lg:grid-cols-12 gap-6">
        {/* 脚本列表 */}
        <div className="lg:col-span-3 bg-white dark:bg-slate-900 rounded-xl border border-slate-200 dark:border-slate-800 shadow-sm overflow-hidden">
          <div className="p-4 border-b border-slate-100 dark:border-slate-800 bg-slate-50 dark:bg-slate-800/50">
            <span className="font-bold text-slate-800 dark:text-slate-100 text-sm">{t('scr.listCount', { n: scripts.length })}</span>
          </div>
          <div className="divide-y divide-slate-100 dark:divide-slate-800">
            {scripts.map((s) => (
              <button
                key={s.id}
                type="button"
                onClick={() => setSelectedId(s.id)}
                className={`w-full text-left p-3 transition-colors ${
                  s.id === selectedId
                    ? 'bg-indigo-50/70 dark:bg-indigo-500/15 border-l-2 border-indigo-500'
                    : 'hover:bg-slate-50 dark:hover:bg-slate-800/50 border-l-2 border-transparent'
                }`}
              >
                <div className="flex items-center justify-between gap-2">
                  <span className="font-bold text-xs text-slate-800 dark:text-slate-100 truncate">{s.name}</span>
                  <span className={`w-2 h-2 rounded-full shrink-0 ${s.stats?.autoDisabled ? 'bg-rose-500' : s.enabled ? 'bg-emerald-500' : 'bg-slate-300 dark:bg-slate-600'}`} />
                </div>
                <div className="text-[11px] text-slate-500 dark:text-slate-400 mt-0.5">
                  {s.trigger.type === 'interval' ? t('scr.triggerIntervalMs', { ms: s.trigger.intervalMs }) : s.trigger.type === 'tagChange' ? t('scr.triggerTagChange') : t('scr.triggerManual')}
                </div>
                {s.stats && s.stats.runs > 0 && (
                  <div className="text-[10px] font-mono tabular-nums mt-0.5 flex flex-wrap items-center gap-1.5">
                    <span className="text-slate-500 dark:text-slate-400">{t('scr.statRuns', { n: s.stats.runs })}</span>
                    {s.stats.errors > 0 && <span className="text-rose-600 dark:text-rose-400 font-bold">{t('scr.statErrors', { n: s.stats.errors })}</span>}
                    {s.stats.autoDisabled && <span className="text-rose-600 dark:text-rose-400 font-bold">{t('scr.autoDisabledBadge')}</span>}
                  </div>
                )}
              </button>
            ))}
            {scripts.length === 0 && <div className="p-6 text-center text-slate-500 dark:text-slate-400 text-xs">{t('scr.empty')}</div>}
          </div>
        </div>

        {/* 编辑器 + 配置 */}
        <div className="lg:col-span-9 space-y-6 min-w-0">
          {!draft ? (
            <div className="bg-white dark:bg-slate-900 rounded-xl border border-slate-200 dark:border-slate-800 shadow-sm p-12 text-center text-slate-500 dark:text-slate-400 text-sm">{t('scr.pickOrCreate')}</div>
          ) : (
            <>
              <div className="bg-white dark:bg-slate-900 rounded-xl border border-slate-200 dark:border-slate-800 shadow-sm overflow-hidden">
                <div className="px-4 md:px-6 py-4 border-b border-slate-200 dark:border-slate-800 flex flex-wrap items-center justify-between gap-3 bg-slate-50 dark:bg-slate-800/50">
                  <div className="flex flex-wrap items-center gap-3 flex-1 min-w-[200px]">
                    <input
                      aria-label={t('scr.title')}
                      value={draft.name}
                      disabled={!canEdit}
                      onChange={(e) => setDraft({ ...draft, name: e.target.value })}
                      className="font-bold text-slate-900 dark:text-slate-100 bg-transparent border-b border-transparent hover:border-slate-300 dark:hover:border-slate-600 focus:border-indigo-500 focus:outline-none text-sm w-44 disabled:opacity-70"
                    />
                    <input
                      aria-label={t('scr.descPlaceholder')}
                      value={draft.description}
                      disabled={!canEdit}
                      onChange={(e) => setDraft({ ...draft, description: e.target.value })}
                      placeholder={t('scr.descPlaceholder')}
                      className="text-xs text-slate-600 dark:text-slate-300 bg-transparent border-b border-transparent hover:border-slate-300 dark:hover:border-slate-600 focus:border-indigo-500 focus:outline-none flex-1 min-w-[140px] disabled:opacity-70"
                    />
                  </div>
                  <div className="flex items-center gap-2 shrink-0 flex-wrap">
                    <button
                      type="button"
                      disabled={!canEdit}
                      title={!canEdit ? ROLE_MIN_HINT.engineer : undefined}
                      onClick={() => setDraft({ ...draft, enabled: !draft.enabled })}
                      className={`px-2.5 py-1 rounded-md text-xs font-bold border disabled:opacity-40 disabled:cursor-not-allowed whitespace-nowrap ${
                        draft.enabled
                          ? 'bg-emerald-50 text-emerald-700 border-emerald-300 dark:bg-emerald-500/15 dark:text-emerald-300 dark:border-emerald-500/40'
                          : 'bg-slate-100 text-slate-600 border-slate-200 dark:bg-slate-800 dark:text-slate-400 dark:border-slate-700'
                      }`}
                    >
                      {draft.enabled ? t('scr.enabled') : t('scr.disabled')}
                    </button>
                    <button
                      type="button"
                      disabled={!canEdit}
                      aria-label={t('dev.tip.delete')}
                      title={!canEdit ? ROLE_MIN_HINT.engineer : t('dev.tip.delete')}
                      onClick={() => void remove()}
                      className="p-2 text-slate-500 dark:text-slate-400 hover:text-rose-600 dark:hover:text-rose-400 hover:bg-rose-50 dark:hover:bg-rose-500/15 rounded-md disabled:opacity-40 disabled:cursor-not-allowed"
                    >
                      <Trash2 className="w-4 h-4" />
                    </button>
                    <button
                      type="button"
                      onClick={() => void save()}
                      disabled={busy || !canEdit}
                      title={!canEdit ? ROLE_MIN_HINT.engineer : undefined}
                      className="flex items-center px-3.5 py-1.5 bg-indigo-600 text-white text-xs font-bold rounded-md hover:bg-indigo-700 disabled:opacity-40 disabled:cursor-not-allowed whitespace-nowrap"
                    >
                      {busy ? <Loader2 className="w-3.5 h-3.5 mr-1.5 animate-spin" /> : <Save className="w-3.5 h-3.5 mr-1.5" />} {t('scr.save')}
                    </button>
                    <button
                      type="button"
                      onClick={() => void run()}
                      disabled={running || !canRun}
                      title={!canRun ? ROLE_MIN_HINT.operator : undefined}
                      className="flex items-center px-3.5 py-1.5 bg-emerald-600 text-white text-xs font-bold rounded-md hover:bg-emerald-700 disabled:opacity-40 disabled:cursor-not-allowed whitespace-nowrap"
                    >
                      {running ? <Loader2 className="w-3.5 h-3.5 mr-1.5 animate-spin" /> : <Play className="w-3.5 h-3.5 mr-1.5" />} {t('scr.run')}
                    </button>
                  </div>
                </div>

                {/* 触发配置 */}
                <div className="px-4 md:px-6 py-3 border-b border-slate-200 dark:border-slate-800 bg-slate-50/70 dark:bg-slate-800/30 flex flex-wrap items-center gap-3 text-xs">
                  <span className="font-semibold text-slate-600 dark:text-slate-300">{t('scr.triggerLabel')}</span>
                  <select
                    aria-label={t('scr.triggerLabel')}
                    disabled={!canEdit}
                    value={draft.trigger.type}
                    onChange={(e) => {
                      const type = e.target.value as GatewayScript['trigger']['type'];
                      const trigger = type === 'interval' ? { type, intervalMs: 2000 } : type === 'tagChange' ? { type, tagId: '' } : { type };
                      setDraft({ ...draft, trigger });
                      if (type === 'interval') setIntervalText('2000');
                    }}
                    className="px-2.5 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded-md font-medium disabled:opacity-60"
                  >
                    <option value="manual">{t('scr.triggerManual')}</option>
                    <option value="interval">{t('scr.triggerInterval')}</option>
                    <option value="tagChange">{t('scr.triggerTagChange')}</option>
                  </select>
                  {draft.trigger.type === 'interval' && (
                    <input
                      type="text"
                      inputMode="numeric"
                      aria-label="Interval (ms)"
                      disabled={!canEdit}
                      value={intervalText}
                      onChange={(e) => setIntervalText(e.target.value)}
                      onBlur={() => {
                        const ms = Number(intervalText);
                        if (Number.isFinite(ms) && ms >= 500) {
                          const clamped = Math.round(ms);
                          setIntervalText(String(clamped));
                          setDraft({ ...draft, trigger: { type: 'interval', intervalMs: clamped } });
                        }
                      }}
                      className="w-28 px-2.5 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded-md font-mono tabular-nums disabled:opacity-60"
                      placeholder="ms"
                    />
                  )}
                  {draft.trigger.type === 'tagChange' && (
                    <div ref={tagPickerRef} className="relative">
                      <button
                        type="button"
                        disabled={!canEdit}
                        onClick={() => {
                          setTagDropdownOpen((o) => !o);
                          setTagQuery('');
                        }}
                        className="w-72 max-w-full flex items-center justify-between gap-2 px-2.5 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded-md font-mono text-left disabled:opacity-60"
                      >
                        <span className="truncate">{selectedTriggerTagLabel || t('scr.tagIdPlaceholder')}</span>
                        <ChevronDown className="w-3.5 h-3.5 text-slate-400 shrink-0" />
                      </button>
                      {tagDropdownOpen && (
                        <div className="absolute left-0 mt-1 w-80 max-w-[90vw] bg-white dark:bg-slate-900 border border-slate-200 dark:border-slate-700 rounded-lg shadow-xl z-30 overflow-hidden">
                          <div className="p-2 border-b border-slate-100 dark:border-slate-800 flex items-center gap-1.5">
                            <Search className="w-3.5 h-3.5 text-slate-400 shrink-0" />
                            <input
                              autoFocus
                              value={tagQuery}
                              onChange={(e) => setTagQuery(e.target.value)}
                              onKeyDown={(e) => {
                                if (e.key === 'Escape') setTagDropdownOpen(false);
                              }}
                              placeholder={t('dev.tags.searchPlaceholder')}
                              className="w-full text-xs bg-transparent text-slate-800 dark:text-slate-100 focus:outline-none"
                            />
                          </div>
                          <div className="max-h-56 overflow-y-auto divide-y divide-slate-100 dark:divide-slate-800">
                            {filteredTriggerTags.map((tag) => (
                              <button
                                key={tag.id}
                                type="button"
                                onClick={() => {
                                  setDraft({ ...draft, trigger: { type: 'tagChange', tagId: tag.id } });
                                  setTagDropdownOpen(false);
                                }}
                                className={`w-full text-left px-3 py-2 hover:bg-indigo-50 dark:hover:bg-indigo-500/15 transition-colors flex items-center justify-between gap-2 ${
                                  draft.trigger.tagId === tag.id ? 'bg-indigo-50/70 dark:bg-indigo-500/20' : ''
                                }`}
                              >
                                <div className="min-w-0">
                                  <div className="font-mono font-semibold text-xs text-slate-800 dark:text-slate-100 truncate">{tag.name}</div>
                                  <div className="text-[11px] text-slate-500 dark:text-slate-400 truncate">{tag.channelName}</div>
                                </div>
                                <span className="text-[10px] font-mono text-slate-500 dark:text-slate-400 shrink-0">{tag.dataType}</span>
                              </button>
                            ))}
                            {filteredTriggerTags.length === 0 && (
                              <div className="p-3 text-center text-xs text-slate-500 dark:text-slate-400">{t('hist.selector.noMatch')}</div>
                            )}
                          </div>
                        </div>
                      )}
                    </div>
                  )}
                </div>

                {/* FR-M8-06 运行状态条 + 崩溃自动禁用横幅 */}
                {selected?.stats?.autoDisabled && (
                  <div className="px-6 py-2.5 bg-rose-50 dark:bg-rose-500/15 border-b border-rose-200 dark:border-rose-500/30 text-[11px] font-semibold text-rose-700 dark:text-rose-300 flex flex-wrap items-center justify-between gap-2">
                    <span>{t('scr.autoDisabledBanner', { error: selected.stats.lastError ?? '' })}</span>
                    <button
                      type="button"
                      disabled={!canEdit}
                      onClick={() => setDraft({ ...draft, enabled: true })}
                      className="px-2.5 py-1 rounded-md bg-white dark:bg-slate-800 border border-rose-300 dark:border-rose-500/40 text-rose-700 dark:text-rose-300 font-bold hover:bg-rose-100 dark:hover:bg-rose-500/20 disabled:opacity-40"
                    >
                      {t('scr.reEnable')}
                    </button>
                  </div>
                )}
                {selected?.stats && selected.stats.runs > 0 && (
                  <div className="px-6 py-2 border-b border-slate-200 dark:border-slate-800 bg-slate-50/70 dark:bg-slate-800/30 flex flex-wrap items-center gap-4 text-[11px] font-mono tabular-nums text-slate-500 dark:text-slate-400">
                    <span>{t('scr.statRuns', { n: selected.stats.runs })}</span>
                    <span>{selected.stats.lastRunAt ? t('scr.statLastRun', { time: new Date(selected.stats.lastRunAt).toLocaleTimeString() }) : ''}</span>
                    {selected.stats.lastDurationMs !== undefined && <span>{t('scr.statDuration', { ms: selected.stats.lastDurationMs })}</span>}
                    {selected.stats.errors > 0 && (
                      <span className="text-rose-600 dark:text-rose-400 font-bold" title={selected.stats.lastError}>{t('scr.statErrors', { n: selected.stats.errors })}</span>
                    )}
                  </div>
                )}

                {/* 规范 §5.7 深色技术面板 + CodeMirror 6 编辑器 */}
                <div className="bg-slate-900">
                  <div className="bg-slate-800 border-b border-slate-700 px-4 py-2 flex items-center justify-between">
                    <div className="flex items-center gap-2">
                      <span className="w-2.5 h-2.5 rounded-full bg-rose-500/80" />
                      <span className="w-2.5 h-2.5 rounded-full bg-amber-500/80" />
                      <span className="w-2.5 h-2.5 rounded-full bg-emerald-500/80" />
                      <span className="ml-2 text-xs font-mono text-slate-300">{draft.name}.js</span>
                    </div>
                    <span className="text-[11px] font-mono text-slate-400">
                      JS · Tab · Ctrl+Space ({tagHints.length} tags)
                    </span>
                  </div>
                  <CodeEditor
                    value={draft.code}
                    onChange={(code) => setDraft((prev) => (prev ? { ...prev, code } : prev))}
                    readOnly={!canEdit}
                    tags={tagHints}
                    ariaLabel={`${draft.name} script editor`}
                  />
                </div>
              </div>

              {/* 输出台 */}
              <div className="bg-white dark:bg-slate-900 rounded-xl border border-slate-200 dark:border-slate-800 shadow-sm overflow-hidden">
                <div className="px-6 py-3 border-b border-slate-100 dark:border-slate-800 bg-slate-50 dark:bg-slate-800/50 flex items-center justify-between">
                  <h4 className="font-bold text-slate-800 dark:text-slate-100 text-sm">{t('scr.consoleTitle')}</h4>
                  <span className="text-[11px] text-slate-500 dark:text-slate-400 font-mono tabular-nums">{t('scr.outputCount', { n: outputs.length })}</span>
                </div>
                <div className="p-4 bg-slate-900 min-h-[100px] max-h-56 overflow-y-auto font-mono text-[11px] leading-5">
                  {outputs.length === 0 ? (
                    <div className="text-slate-400">{t('scr.noOutput')}</div>
                  ) : (
                    outputs.map((line, i) => (
                      <div
                        key={i}
                        className={
                          line.startsWith('✗')
                            ? 'text-rose-400'
                            : line.startsWith('Write ')
                              ? 'text-cyan-300'
                              : 'text-slate-200'
                        }
                      >
                        {line}
                      </div>
                    ))
                  )}
                </div>
              </div>
            </>
          )}
        </div>
      </div>
    </div>
  );
}
