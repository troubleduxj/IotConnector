import React, { useEffect, useMemo, useState } from 'react';
import { BookMarked, AlertTriangle, Plus, Layers } from 'lucide-react';
import {
  applyTemplate,
  type ApplyTemplateResponse,
  type DeviceTemplate,
  type GatewayChannel,
  type GatewayTag,
} from '../../api';
import { Modal, Button, Badge } from '../../components/ui';
import { useI18n } from '../../i18n';
import { toast } from '../../components/Toast';
import {
  defaultVarValue,
  extractTemplateVars,
  previewTemplateAddress,
  supportsAddressOffset,
} from './templateUtils';

export interface ApplyTemplateModalProps {
  open: boolean;
  onClose: () => void;
  mode: 'create_channel' | 'append_tags';
  /** create_channel 模式下传入已选模板；append_tags 模式下传入同协议候选模板列表 */
  template?: DeviceTemplate | null;
  templates?: DeviceTemplate[];
  targetChannel?: GatewayChannel | null;
  existingTags?: GatewayTag[];
  onApplied: (res: ApplyTemplateResponse) => Promise<void>;
}

export default function ApplyTemplateModal({
  open,
  onClose,
  mode,
  template,
  templates = [],
  targetChannel,
  existingTags = [],
  onApplied,
}: ApplyTemplateModalProps): React.JSX.Element {
  const { t } = useI18n();
  const [selectedTplId, setSelectedTplId] = useState('');
  const [channelName, setChannelName] = useState('');
  const [host, setHost] = useState('192.168.1.100');
  const [portText, setPortText] = useState('502');
  const [tagPrefix, setTagPrefix] = useState('');
  const [offsetText, setOffsetText] = useState('0');
  const [vars, setVars] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState(false);

  const matchingTemplates = useMemo(() => {
    if (mode === 'create_channel' && template) return [template];
    if (!targetChannel) return templates;
    return templates.filter((item) => item.protocol === targetChannel.protocol);
  }, [mode, template, templates, targetChannel]);

  const activeTemplate = useMemo(
    () =>
      (mode === 'create_channel' ? template : matchingTemplates.find((item) => item.id === selectedTplId)) ??
      matchingTemplates[0] ??
      null,
    [mode, template, matchingTemplates, selectedTplId],
  );

  const tplVars = useMemo(
    () => (activeTemplate ? extractTemplateVars(activeTemplate.tags) : []),
    [activeTemplate],
  );

  useEffect(() => {
    if (!open) return;
    const initialTpl = mode === 'create_channel' ? template : matchingTemplates[0] ?? null;
    setSelectedTplId(initialTpl?.id ?? '');
    setChannelName(initialTpl ? `${initialTpl.model || initialTpl.protocol}-01`.replace(/\s+/g, '-') : '');
    setHost('192.168.1.100');
    setPortText(String(initialTpl?.defaultPort ?? 502));
    setTagPrefix(mode === 'append_tags' ? (targetChannel?.name ?? '') : '');
    setOffsetText('0');
    const initVars: Record<string, string> = {};
    if (initialTpl) {
      for (const v of extractTemplateVars(initialTpl.tags)) {
        initVars[v] = defaultVarValue(v);
      }
    }
    setVars(initVars);
  }, [open, mode, template, targetChannel, matchingTemplates]);

  useEffect(() => {
    if (!activeTemplate) return;
    setVars((prev) => {
      const next: Record<string, string> = {};
      for (const v of extractTemplateVars(activeTemplate.tags)) {
        next[v] = prev[v] ?? defaultVarValue(v);
      }
      return next;
    });
  }, [activeTemplate]);

  const existingAddrSet = useMemo(
    () => new Set(existingTags.map((tg) => tg.address.trim().toLowerCase())),
    [existingTags],
  );

  const parsedOffset = Number(offsetText);
  const safeOffset = Number.isFinite(parsedOffset) ? Math.trunc(parsedOffset) : 0;
  const effectivePrefix = (tagPrefix.trim() || (mode === 'create_channel' ? channelName.trim() : targetChannel?.name ?? '')).trim();

  const previewRows = useMemo(() => {
    if (!activeTemplate) return [];
    return activeTemplate.tags.map((item) => {
      const resolved = previewTemplateAddress(activeTemplate.protocol, item.address, vars, safeOffset);
      const duplicate = mode === 'append_tags' && existingAddrSet.has(resolved.address.trim().toLowerCase());
      return {
        key: item.key,
        name: effectivePrefix ? `${effectivePrefix}.${item.key}` : item.key,
        address: resolved.address,
        error: resolved.error,
        dataType: item.dataType,
        unit: item.unit ?? '',
        scale: item.scale || 1,
        duplicate,
      };
    });
  }, [activeTemplate, vars, safeOffset, effectivePrefix, mode, existingAddrSet]);

  const hasPreviewError = previewRows.some((r) => Boolean(r.error));
  const canSubmit =
    Boolean(activeTemplate) &&
    !hasPreviewError &&
    !busy &&
    (mode === 'append_tags'
      ? Boolean(targetChannel?.id)
      : Boolean(channelName.trim() && host.trim() && Number.isInteger(Number(portText)) && Number(portText) >= 1 && Number(portText) <= 65535));

  const submit = async (): Promise<void> => {
    if (!activeTemplate || !canSubmit) return;
    setBusy(true);
    try {
      const res = await applyTemplate(
        activeTemplate.id,
        mode === 'create_channel'
          ? {
              mode: 'create_channel',
              channelName: channelName.trim(),
              host: host.trim(),
              port: Number(portText),
              pollIntervalMs: activeTemplate.pollIntervalMs,
              enabled: true,
              tagPrefix: tagPrefix.trim() || channelName.trim(),
              vars,
              addressOffset: safeOffset,
            }
          : {
              mode: 'append_tags',
              channelId: targetChannel?.id,
              tagPrefix: tagPrefix.trim() || targetChannel?.name,
              vars,
              addressOffset: safeOffset,
              skipDuplicates: true,
            },
      );
      await onApplied(res);
      onClose();
    } catch (e) {
      toast(e instanceof Error ? e.message : String(e), false);
    } finally {
      setBusy(false);
    }
  };

  return (
    <Modal
      open={open}
      onClose={() => {
        if (!busy) onClose();
      }}
      title={
        <span className="inline-flex items-center gap-2">
          <BookMarked className="w-4 h-4 text-violet-600 dark:text-violet-400" />
          {mode === 'create_channel'
            ? `${t('dev.tpl.applyCreateTitle')}${activeTemplate ? ` · ${activeTemplate.name}` : ''}`
            : `${t('dev.tpl.applyAppendTitle')} · ${targetChannel?.name ?? ''}`}
        </span>
      }
      maxWidthClass="max-w-3xl"
      footer={
        <>
          <Button variant="secondary" size="sm" onClick={onClose} disabled={busy}>
            {t('common.cancel')}
          </Button>
          <Button
            variant="primary"
            size="sm"
            loading={busy}
            disabled={!canSubmit}
            icon={mode === 'create_channel' ? <Plus className="w-3.5 h-3.5" /> : <Layers className="w-3.5 h-3.5" />}
            onClick={() => void submit()}
          >
            {mode === 'create_channel'
              ? t('dev.tpl.applyConfirmCreate', { n: previewRows.length })
              : t('dev.tpl.applyConfirmAppend', { n: previewRows.filter((r) => !r.duplicate).length })}
          </Button>
        </>
      }
    >
      {!activeTemplate ? (
        <div className="py-8 text-center text-xs text-slate-500 dark:text-slate-400">
          {t('dev.tpl.noMatchingProtocol')}
        </div>
      ) : (
        <div className="space-y-4 text-xs">
          {mode === 'append_tags' && (
            <div>
              <label htmlFor="apply-tpl-select" className="block font-semibold text-slate-600 dark:text-slate-300 mb-1.5">
                {t('dev.tpl.selectTemplate')}
              </label>
              <select
                id="apply-tpl-select"
                value={activeTemplate.id}
                onChange={(e) => setSelectedTplId(e.target.value)}
                className="w-full px-3 py-2 border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded-md text-xs font-medium"
              >
                {matchingTemplates.map((item) => (
                  <option key={item.id} value={item.id}>
                    {item.name} ({t('dev.tpl.tagCount', { n: item.tags.length })})
                  </option>
                ))}
              </select>
            </div>
          )}

          {mode === 'create_channel' && (
            <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
              <div>
                <label htmlFor="apply-ch-name" className="block font-semibold text-slate-600 dark:text-slate-300 mb-1">
                  {t('dev.field.channelName')}
                </label>
                <input
                  id="apply-ch-name"
                  value={channelName}
                  onChange={(e) => setChannelName(e.target.value)}
                  className="w-full px-2.5 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded font-mono"
                />
              </div>
              <div>
                <label htmlFor="apply-ch-host" className="block font-semibold text-slate-600 dark:text-slate-300 mb-1">
                  {t('dev.field.hostAddress')}
                </label>
                <input
                  id="apply-ch-host"
                  value={host}
                  onChange={(e) => setHost(e.target.value)}
                  className="w-full px-2.5 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded font-mono"
                />
              </div>
              <div>
                <label htmlFor="apply-ch-port" className="block font-semibold text-slate-600 dark:text-slate-300 mb-1">
                  {t('dev.common.port')}
                </label>
                <input
                  id="apply-ch-port"
                  type="text"
                  inputMode="numeric"
                  value={portText}
                  onChange={(e) => setPortText(e.target.value)}
                  className="w-full px-2.5 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded font-mono"
                />
              </div>
            </div>
          )}

          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <div>
              <label htmlFor="apply-tag-prefix" className="block font-semibold text-slate-600 dark:text-slate-300 mb-1">
                {t('dev.tpl.tagPrefix')}
              </label>
              <input
                id="apply-tag-prefix"
                value={tagPrefix}
                onChange={(e) => setTagPrefix(e.target.value)}
                placeholder={mode === 'create_channel' ? channelName || 'Meter01' : targetChannel?.name || 'Meter02'}
                className="w-full px-2.5 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded font-mono"
              />
            </div>

            {supportsAddressOffset(activeTemplate.protocol) && (
              <div>
                <label htmlFor="apply-addr-offset" className="block font-semibold text-slate-600 dark:text-slate-300 mb-1">
                  {t('dev.tpl.addressOffset')}
                </label>
                <input
                  id="apply-addr-offset"
                  type="text"
                  inputMode="numeric"
                  value={offsetText}
                  onChange={(e) => setOffsetText(e.target.value)}
                  className="w-full px-2.5 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded font-mono"
                />
                <p className="text-[11px] text-slate-500 dark:text-slate-400 mt-0.5">{t('dev.tpl.addressOffsetHint')}</p>
              </div>
            )}
          </div>

          {tplVars.length > 0 && (
            <div className="p-3 rounded-lg bg-violet-50/70 dark:bg-violet-500/10 border border-violet-200 dark:border-violet-500/30 space-y-2">
              <div className="font-bold text-violet-800 dark:text-violet-200">{t('dev.tpl.varsSection')}</div>
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
                {tplVars.map((vName) => (
                  <div key={vName} className="flex items-center gap-2">
                    <span className="font-mono font-bold text-violet-700 dark:text-violet-300 shrink-0">{`{{${vName}}}`}</span>
                    <input
                      id={`apply-var-${vName}`}
                      aria-label={`var-${vName}`}
                      type="text"
                      value={vars[vName] ?? ''}
                      onChange={(e) => setVars((prev) => ({ ...prev, [vName]: e.target.value }))}
                      className="flex-1 px-2.5 py-1 border border-violet-300 dark:border-violet-500/40 bg-white dark:bg-slate-900 text-slate-800 dark:text-slate-100 rounded font-mono"
                    />
                  </div>
                ))}
              </div>
            </div>
          )}

          {hasPreviewError && (
            <div className="px-3 py-2 rounded-lg bg-rose-50 dark:bg-rose-500/15 border border-rose-300 dark:border-rose-500/40 text-rose-700 dark:text-rose-300 flex items-center gap-2">
              <AlertTriangle className="w-4 h-4 shrink-0" />
              <span>{t('dev.tpl.addrErrHint')}</span>
            </div>
          )}

          <div className="border border-slate-200 dark:border-slate-700 rounded-lg overflow-hidden">
            <div className="px-3 py-2 bg-slate-50 dark:bg-slate-800/70 border-b border-slate-200 dark:border-slate-700 font-bold text-slate-700 dark:text-slate-200 flex items-center justify-between">
              <span>{t('dev.tpl.previewTitle', { n: previewRows.length })}</span>
              <Badge tone="brand">{activeTemplate.protocol}</Badge>
            </div>
            <div className="max-h-56 overflow-y-auto">
              <table className="w-full text-left text-[11px]">
                <thead className="bg-slate-50/70 dark:bg-slate-800/40 text-slate-500 dark:text-slate-400 border-b border-slate-200 dark:border-slate-800">
                  <tr>
                    <th className="px-3 py-1.5">{t('dev.col.name')}</th>
                    <th className="px-3 py-1.5">{t('dev.col.address')}</th>
                    <th className="px-3 py-1.5">{t('dev.col.type')}</th>
                    <th className="px-3 py-1.5">{t('dev.common.unit')}</th>
                    <th className="px-3 py-1.5">{t('dev.col.scale')}</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-slate-100 dark:divide-slate-800 font-mono">
                  {previewRows.map((row) => (
                    <tr key={row.key} className={row.error ? 'bg-rose-50/60 dark:bg-rose-500/10' : row.duplicate ? 'opacity-55' : ''}>
                      <td className="px-3 py-1.5 font-semibold text-slate-800 dark:text-slate-100">
                        {row.name}
                        {row.duplicate && <span className="ml-1.5"><Badge tone="warn">{t('dev.tpl.skipDupBadge')}</Badge></span>}
                      </td>
                      <td className={`px-3 py-1.5 ${row.error ? 'text-rose-600 dark:text-rose-400 font-bold' : 'text-indigo-700 dark:text-indigo-300'}`}>
                        {row.address}
                        {row.error && <span className="ml-1">({row.error})</span>}
                      </td>
                      <td className="px-3 py-1.5 text-slate-600 dark:text-slate-300">{row.dataType}</td>
                      <td className="px-3 py-1.5 text-slate-600 dark:text-slate-300">{row.unit || '—'}</td>
                      <td className="px-3 py-1.5 text-slate-600 dark:text-slate-300">×{row.scale}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </div>
        </div>
      )}
    </Modal>
  );
}
