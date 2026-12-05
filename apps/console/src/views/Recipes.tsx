import React, { useEffect, useMemo, useRef, useState } from 'react';
import { Download, Plus, Save, Trash2, Loader2, CheckCircle2, XCircle, Copy, Upload, History } from 'lucide-react';
import {
  fetchRecipes, createRecipe, updateRecipe, deleteRecipe, downloadRecipe,
  fetchRecipeDownloads, duplicateRecipe, exportRecipe, importRecipe,
  fetchGatewayTags, type Recipe, type RecipeDownloadRecord, type GatewayTag, type DownloadResultItem,
} from '../api';
import { toast } from '../components/Toast';
import { confirmDialog } from '../components/confirm';
import { useI18n } from '../i18n';
import { useAuth, ROLE_MIN_HINT } from '../auth';

/** 配方管理（PRD M6）：位号绑定参数集 + 批量下发（未保存草稿保护、按位号类型渲染输入控件、逐项回报结果）。 */

interface DraftRecipeItem {
  tagId: string;
  rawValue: string;
}

interface RecipeDraft {
  id: string;
  name: string;
  description: string;
  items: DraftRecipeItem[];
}

export default function Recipes() {
  const { t } = useI18n();
  const { can } = useAuth();
  const canEdit = can('engineer');
  const canDownload = can('operator');
  const [recipes, setRecipes] = useState<Recipe[]>([]);
  const [tags, setTags] = useState<GatewayTag[]>([]);
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const [draft, setDraft] = useState<RecipeDraft | null>(null);
  const [busy, setBusy] = useState(false);
  const [downloadResults, setDownloadResults] = useState<{ recipeId: string; ok: boolean; results: DownloadResultItem[] } | null>(null);
  const [downloads, setDownloads] = useState<RecipeDownloadRecord[]>([]);
  const importFileRef = useRef<HTMLInputElement>(null);

  const load = async (preferId?: string): Promise<void> => {
    const [r, tg, dl] = await Promise.all([fetchRecipes(), fetchGatewayTags(), fetchRecipeDownloads()]);
    setRecipes(r);
    setTags(tg);
    setDownloads(dl);
    setSelectedId((prev) => {
      const target = preferId ?? prev;
      return target && r.some((x) => x.id === target) ? target : r[0]?.id ?? null;
    });
  };

  useEffect(() => {
    void load().catch((e) => toast(String((e as Error).message ?? e), false));
  }, []);

  // FR-M6-04 下发记录轮询（5s）
  useEffect(() => {
    const timer = setInterval(() => { fetchRecipeDownloads().then(setDownloads).catch(() => undefined); }, 5000);
    return () => clearInterval(timer);
  }, []);

  useEffect(() => {
    const r = recipes.find((x) => x.id === selectedId);
    setDraft(
      r
        ? {
            id: r.id,
            name: r.name,
            description: r.description ?? '',
            items: r.items.map((it) => ({ tagId: it.tagId, rawValue: String(it.value) })),
          }
        : null,
    );
    setDownloadResults(null);
  }, [selectedId, recipes]);

  const selected = recipes.find((x) => x.id === selectedId) ?? null;

  const parseDraftItems = (items: DraftRecipeItem[]): { ok: true; parsed: Recipe['items'] } | { ok: false; error: string } => {
    const parsed: Recipe['items'] = [];
    for (const it of items) {
      const tag = tags.find((tg) => tg.id === it.tagId);
      const dt = tag?.dataType ?? 'Float';
      if (dt === 'Bool') {
        const lower = it.rawValue.trim().toLowerCase();
        parsed.push({ tagId: it.tagId, value: lower === 'true' || lower === '1' });
      } else if (dt === 'String') {
        parsed.push({ tagId: it.tagId, value: it.rawValue });
      } else {
        const trimmed = it.rawValue.trim();
        const num = Number(trimmed);
        if (trimmed === '' || !Number.isFinite(num)) {
          return { ok: false, error: `位号「${tag?.name ?? it.tagId}」的设定值 "${it.rawValue}" 不是有效数字` };
        }
        parsed.push({ tagId: it.tagId, value: num });
      }
    }
    return { ok: true, parsed };
  };

  const isDirty = useMemo(() => {
    if (!draft || !selected) return false;
    if (draft.name !== selected.name || draft.description !== (selected.description ?? '')) return true;
    if (draft.items.length !== selected.items.length) return true;
    return draft.items.some((it, idx) => it.tagId !== selected.items[idx].tagId || it.rawValue !== String(selected.items[idx].value));
  }, [draft, selected]);

  const save = async (): Promise<boolean> => {
    if (!draft || !canEdit) return false;
    const check = parseDraftItems(draft.items);
    if (check.ok === false) {
      toast(check.error, false);
      return false;
    }
    setBusy(true);
    try {
      const payload = { name: draft.name, description: draft.description, items: check.parsed };
      if (selected) {
        await updateRecipe(draft.id, payload);
        await load(draft.id);
      } else {
        const created = await createRecipe(payload);
        await load(created.id);
      }
      toast(t('rec.toastSaved'));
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
    if (!(await confirmDialog({ title: t('rec.confirmDelete', { name: selected.name }), danger: true }))) return;
    try {
      await deleteRecipe(selected.id);
      await load();
      toast(t('rec.toastDeleted'));
    } catch (e) {
      toast(String((e as Error).message ?? e), false);
    }
  };

  const doDownload = async (): Promise<void> => {
    if (!draft || !selected || !canDownload) return;
    if (isDirty) {
      if (!canEdit) {
        toast('当前有未保存修改，请联系工程师保存后再下发', false);
        return;
      }
      const saveFirst = await confirmDialog({
        title: '存在未保存的配方修改',
        message: '当前编辑内容尚未保存。是否先保存修改再执行下发？',
        confirmText: '保存并下发',
      });
      if (!saveFirst) return;
      const ok = await save();
      if (!ok) return;
    }
    const lines = draft.items.map((it) => {
      const tag = tags.find((tg) => tg.id === it.tagId);
      return `${tag?.name ?? it.tagId}: ${it.rawValue}`;
    });
    if (!(await confirmDialog({ title: t('rec.confirmDownloadTitle', { name: draft.name }), message: lines.join('\n'), confirmText: t('rec.download') }))) return;
    setBusy(true);
    try {
      const res = await downloadRecipe(draft.id);
      setDownloadResults({ recipeId: draft.id, ok: res.ok, results: res.results });
      setDownloads(await fetchRecipeDownloads());
      toast(res.ok ? '配方下发成功' : '配方部分位号下发失败', res.ok);
    } catch (e) {
      toast(String((e as Error).message ?? e), false);
    } finally {
      setBusy(false);
    }
  };

  // FR-M6-04 复制 / 导出 / 导入
  const doDuplicate = async (): Promise<void> => {
    if (!selected || !canEdit) return;
    try {
      const copy = await duplicateRecipe(selected.id);
      await load(copy.id);
      toast(t('rec.toastDuplicated', { name: copy.name }));
    } catch (e) {
      toast(String((e as Error).message ?? e), false);
    }
  };

  const doExport = async (): Promise<void> => {
    if (!selected || !canEdit) return;
    try {
      await exportRecipe(selected.id, selected.name);
    } catch {
      toast(t('rec.exportFailed'), false);
    }
  };

  const doImportFile = async (file: File): Promise<void> => {
    try {
      const bundle = JSON.parse(await file.text()) as { recipe?: { name?: string } };
      if (!bundle?.recipe?.name) { toast(t('rec.importBadFormat'), false); return; }
      const created = await importRecipe(bundle);
      await load(created.id);
      toast(t('rec.importDone', { name: created.name }));
    } catch (e) {
      toast(`${t('rec.importFailed')}: ${e instanceof Error ? e.message : String(e)}`, false);
    }
  };

  return (
    <div className="space-y-6">
      <div className="flex justify-between items-center">
        <div>
          <h2 className="text-lg font-bold text-slate-800">{t('rec.title')}</h2>
          <p className="text-sm text-slate-500 mt-1">{t('rec.subtitle')}</p>
        </div>
        <button
          disabled={!canEdit}
          title={!canEdit ? ROLE_MIN_HINT.engineer : undefined}
          onClick={() => {
            void createRecipe({ name: t('rec.defaultRecipeName'), description: '', items: [] })
              .then((r) => load(r.id))
              .catch((e) => toast(String((e as Error).message ?? e), false));
          }}
          className="flex items-center px-4 py-2 bg-indigo-600 text-white text-sm font-medium rounded-md hover:bg-indigo-700 disabled:opacity-40 disabled:cursor-not-allowed"
        >
          <Plus className="w-4 h-4 mr-2" /> {t('rec.newRecipe')}
        </button>
      </div>
      <input
        ref={importFileRef}
        type="file"
        accept=".json,application/json"
        className="hidden"
        onChange={(e) => {
          const f = e.target.files?.[0];
          if (f) void doImportFile(f);
          e.target.value = '';
        }}
      />

      <div className="grid grid-cols-1 lg:grid-cols-12 gap-6">
        <div className="lg:col-span-4 bg-white rounded-xl border border-slate-200 shadow-sm overflow-hidden">
          <div className="p-4 border-b border-slate-100 bg-slate-50/70">
            <span className="font-bold text-slate-800 text-sm">{t('rec.libraryCount', { n: recipes.length })}</span>
          </div>
          <div className="divide-y divide-slate-100">
            {recipes.map((recipe) => (
              <button
                key={recipe.id}
                onClick={() => setSelectedId(recipe.id)}
                className={`w-full text-left p-3.5 transition-colors ${recipe.id === selectedId ? 'bg-indigo-50/50 border-l-2 border-indigo-500' : 'hover:bg-slate-50 border-l-2 border-transparent'}`}
              >
                <div className="font-bold text-xs text-slate-800 flex items-center gap-1.5">
                  <span className="truncate">{recipe.name}</span>
                  <span className="shrink-0 px-1 py-0.5 rounded bg-indigo-50 text-indigo-600 text-[9px] font-mono font-bold">v{recipe.version ?? 1}</span>
                </div>
                <div className="text-[10px] text-slate-400 mt-0.5 truncate">{recipe.description || '—'} · {t('rec.paramCount', { n: recipe.items.length })}</div>
              </button>
            ))}
            {recipes.length === 0 && <div className="p-6 text-center text-slate-400 text-xs">{t('rec.emptyRecipes')}</div>}
          </div>
        </div>

        <div className="lg:col-span-8 bg-white rounded-xl border border-slate-200 shadow-sm overflow-hidden">
          {!draft || !selected ? (
            <div className="p-12 text-center text-slate-400 text-sm">{t('rec.selectPrompt')}</div>
          ) : (
            <div className="p-6 space-y-5">
              <div className="flex items-center justify-between gap-2 flex-wrap">
                <div className="flex items-center gap-2">
                  <input
                    value={draft.name}
                    disabled={!canEdit}
                    onChange={(e) => setDraft({ ...draft, name: e.target.value })}
                    className="font-bold text-slate-900 bg-transparent border-b border-transparent hover:border-slate-300 focus:border-indigo-500 focus:outline-none text-base w-52 disabled:opacity-70"
                  />
                  <span className="px-1.5 py-0.5 rounded bg-indigo-50 text-indigo-600 text-[10px] font-mono font-bold">v{selected.version ?? 1}</span>
                  {isDirty && (
                    <span className="px-1.5 py-0.5 rounded bg-amber-50 border border-amber-200 text-amber-700 text-[10px] font-bold">未保存</span>
                  )}
                </div>
                <div className="flex items-center gap-2 flex-wrap">
                  <button
                    onClick={() => void remove()}
                    disabled={!canEdit}
                    title={!canEdit ? ROLE_MIN_HINT.engineer : '删除配方'}
                    className="p-2 text-slate-400 hover:text-red-600 hover:bg-red-50 rounded-md disabled:opacity-40 disabled:cursor-not-allowed"
                  >
                    <Trash2 className="w-4 h-4" />
                  </button>
                  <button
                    onClick={() => importFileRef.current?.click()}
                    disabled={!canEdit}
                    title={!canEdit ? ROLE_MIN_HINT.engineer : t('rec.import')}
                    className="flex items-center px-2.5 py-1.5 text-slate-600 bg-slate-100 text-xs font-bold rounded-md hover:bg-slate-200 disabled:opacity-40 disabled:cursor-not-allowed"
                  >
                    <Upload className="w-3.5 h-3.5 mr-1" /> {t('rec.import')}
                  </button>
                  <button
                    onClick={() => void doDuplicate()}
                    disabled={!selected || !canEdit}
                    title={!canEdit ? ROLE_MIN_HINT.engineer : t('rec.duplicate')}
                    className="flex items-center px-2.5 py-1.5 text-slate-600 bg-slate-100 text-xs font-bold rounded-md hover:bg-slate-200 disabled:opacity-40 disabled:cursor-not-allowed"
                  >
                    <Copy className="w-3.5 h-3.5 mr-1" /> {t('rec.duplicate')}
                  </button>
                  <button
                    onClick={() => void doExport()}
                    disabled={!selected || !canEdit}
                    title={!canEdit ? ROLE_MIN_HINT.engineer : t('rec.export')}
                    className="flex items-center px-2.5 py-1.5 text-slate-600 bg-slate-100 text-xs font-bold rounded-md hover:bg-slate-200 disabled:opacity-40 disabled:cursor-not-allowed"
                  >
                    <Upload className="w-3.5 h-3.5 mr-1 rotate-180" /> {t('rec.export')}
                  </button>
                  <button
                    onClick={() => void save()}
                    disabled={busy || !canEdit}
                    title={!canEdit ? ROLE_MIN_HINT.engineer : undefined}
                    className="flex items-center px-3.5 py-1.5 bg-indigo-600 text-white text-xs font-bold rounded-md hover:bg-indigo-700 disabled:opacity-40 disabled:cursor-not-allowed"
                  >
                    {busy ? <Loader2 className="w-3.5 h-3.5 mr-1.5 animate-spin" /> : <Save className="w-3.5 h-3.5 mr-1.5" />} {t('rec.save')}
                  </button>
                  <button
                    onClick={() => void doDownload()}
                    disabled={busy || draft.items.length === 0 || !canDownload}
                    title={!canDownload ? ROLE_MIN_HINT.operator : undefined}
                    className="flex items-center px-3.5 py-1.5 bg-slate-800 text-white text-xs font-bold rounded-md hover:bg-slate-700 disabled:opacity-40 disabled:cursor-not-allowed"
                  >
                    {busy ? <Loader2 className="w-3.5 h-3.5 mr-1.5 animate-spin" /> : <Download className="w-3.5 h-3.5 mr-1.5" />} {t('rec.download')}
                  </button>
                </div>
              </div>

              <input
                value={draft.description}
                disabled={!canEdit}
                onChange={(e) => setDraft({ ...draft, description: e.target.value })}
                placeholder={t('rec.descriptionPlaceholder')}
                className="w-full px-3 py-2 border border-slate-300 rounded-md text-sm disabled:bg-slate-50"
              />

              <div>
                <div className="flex items-center justify-between mb-2">
                  <h4 className="text-xs font-bold text-slate-400 uppercase tracking-wider">{t('rec.paramSetTitle')}</h4>
                  <button
                    disabled={!canEdit}
                    title={!canEdit ? ROLE_MIN_HINT.engineer : undefined}
                    onClick={() => {
                      const first = tags[0];
                      const defaultRaw = first?.dataType === 'Bool' ? 'false' : first?.dataType === 'String' ? '' : '0';
                      setDraft({ ...draft, items: [...draft.items, { tagId: first?.id ?? '', rawValue: defaultRaw }] });
                    }}
                    className="text-[11px] font-bold text-indigo-600 hover:text-indigo-800 flex items-center gap-1 disabled:opacity-40 disabled:cursor-not-allowed"
                  >
                    <Plus className="w-3 h-3" /> {t('rec.addParam')}
                  </button>
                </div>
                <div className="space-y-2">
                  {draft.items.map((item, i) => {
                    const tag = tags.find((tg) => tg.id === item.tagId);
                    const isBool = tag?.dataType === 'Bool';
                    const isStr = tag?.dataType === 'String';
                    return (
                      <div key={i} className="flex items-center gap-2">
                        <select
                          disabled={!canEdit}
                          value={item.tagId}
                          onChange={(e) => {
                            const nextTag = tags.find((tg) => tg.id === e.target.value);
                            const items = [...draft.items];
                            let nextVal = item.rawValue;
                            if (nextTag?.dataType === 'Bool' && nextVal !== 'true' && nextVal !== 'false') nextVal = 'false';
                            items[i] = { tagId: e.target.value, rawValue: nextVal };
                            setDraft({ ...draft, items });
                          }}
                          className="flex-1 px-2 py-1.5 border border-slate-300 rounded-md text-xs font-mono disabled:bg-slate-50"
                        >
                          {tags.map((tg) => <option key={tg.id} value={tg.id}>{tg.name} ({tg.dataType})</option>)}
                        </select>
                        <span className="text-slate-400 text-xs">=</span>
                        {isBool ? (
                          <select
                            disabled={!canEdit}
                            value={item.rawValue.toLowerCase() === 'true' || item.rawValue === '1' ? 'true' : 'false'}
                            onChange={(e) => {
                              const items = [...draft.items];
                              items[i] = { ...item, rawValue: e.target.value };
                              setDraft({ ...draft, items });
                            }}
                            className="w-32 px-2 py-1.5 border border-slate-300 rounded-md text-xs font-mono font-bold bg-slate-50 disabled:opacity-60"
                          >
                            <option value="true">TRUE</option>
                            <option value="false">FALSE</option>
                          </select>
                        ) : (
                          <input
                            type="text"
                            inputMode={isStr ? 'text' : 'decimal'}
                            disabled={!canEdit}
                            value={item.rawValue}
                            onChange={(e) => {
                              const items = [...draft.items];
                              items[i] = { ...item, rawValue: e.target.value };
                              setDraft({ ...draft, items });
                            }}
                            className="w-32 px-2 py-1.5 border border-slate-300 rounded-md text-xs font-mono disabled:bg-slate-50"
                          />
                        )}
                        <button
                          disabled={!canEdit}
                          onClick={() => setDraft({ ...draft, items: draft.items.filter((_, k) => k !== i) })}
                          className="p-1 text-slate-400 hover:text-red-600 disabled:opacity-40 disabled:cursor-not-allowed"
                        >
                          <Trash2 className="w-3.5 h-3.5" />
                        </button>
                      </div>
                    );
                  })}
                  {draft.items.length === 0 && <div className="text-xs text-slate-400 py-2">{t('rec.noParams')}</div>}
                </div>
              </div>

              {downloadResults?.recipeId === draft.id && (
                <div className={`rounded-lg border overflow-hidden text-xs ${downloadResults.ok ? 'bg-emerald-50 border-emerald-200' : 'bg-amber-50 border-amber-200'}`}>
                  <div className="px-4 py-2 font-bold flex items-center gap-2 text-slate-800">
                    {downloadResults.ok ? <CheckCircle2 className="w-4 h-4 text-emerald-600" /> : <XCircle className="w-4 h-4 text-amber-600" />}
                    {t('rec.downloadSummary', { ok: downloadResults.results.filter((r) => r.ok).length, total: downloadResults.results.length })}
                  </div>
                  <div className="divide-y divide-white/60">
                    {downloadResults.results.map((r, i) => (
                      <div key={i} className="px-4 py-1.5 flex items-center gap-2 font-mono text-[11px]">
                        {r.ok ? <CheckCircle2 className="w-3 h-3 text-emerald-600" /> : <XCircle className="w-3 h-3 text-rose-600" />}
                        <span className="font-bold text-slate-700">{r.name ?? r.tagId}</span>
                        <span className="text-slate-500">= {String(r.value)}</span>
                        {r.error && <span className="text-rose-600">{r.error}</span>}
                      </div>
                    ))}
                  </div>
                </div>
              )}

              <p className="text-[11px] text-slate-400">{t('rec.hint')}</p>
            </div>
          )}
        </div>
      </div>

      {/* FR-M6-04 下发记录（5s 轮询） */}
      <div className="bg-white rounded-xl border border-slate-200 shadow-sm overflow-hidden">
        <div className="px-6 py-4 border-b border-slate-100 bg-slate-50 flex items-center justify-between">
          <h3 className="font-bold text-slate-800 text-sm flex items-center gap-2">
            <History className="w-4 h-4 text-indigo-600" /> {t('rec.downloadHistory')}
          </h3>
          <span className="text-[11px] text-slate-400 font-mono">{t('rec.downloadHistoryCount', { n: downloads.length })}</span>
        </div>
        {downloads.length === 0 ? (
          <div className="p-8 text-center text-slate-400 text-xs">{t('rec.emptyDownloads')}</div>
        ) : (
          <div className="divide-y divide-slate-100">
            {downloads.slice(0, 20).map((d) => (
              <div key={d.id} className="px-6 py-2.5 flex items-center gap-4 text-xs">
                {d.ok ? <CheckCircle2 className="w-4 h-4 text-emerald-600 shrink-0" /> : <XCircle className="w-4 h-4 text-amber-600 shrink-0" />}
                <span className="font-mono text-slate-400 shrink-0">{new Date(d.at).toLocaleString()}</span>
                <span className="font-bold text-slate-700">{d.recipeName}</span>
                <span className="px-1 py-0.5 rounded bg-indigo-50 text-indigo-600 text-[10px] font-mono font-bold">v{d.version}</span>
                <span className="text-slate-500">{t('rec.dlBy', { user: d.by })}</span>
                <span className={`ml-auto font-mono font-bold ${d.ok ? 'text-emerald-600' : 'text-amber-600'}`}>
                  {t('rec.dlResult', { ok: d.okCount, total: d.totalCount })}
                </span>
              </div>
            ))}
          </div>
        )}
      </div>
    </div>
  );
}
