import React, { useEffect, useState } from 'react';
import { BookMarked, Plus, Save, Trash2 } from 'lucide-react';
import { PROTOCOL_CONFIGS, type Protocol } from '../../shared';
import {
  createTemplate,
  saveChannelAsTemplate,
  updateTemplate,
  type DeviceTemplate,
  type DeviceTemplateTag,
  type GatewayChannel,
} from '../../api';
import { Modal, Button } from '../../components/ui';
import { TAG_DATA_TYPES } from '../../utils/csv';
import { useI18n } from '../../i18n';
import { toast } from '../../components/Toast';

export interface SaveTemplateModalProps {
  open: boolean;
  onClose: () => void;
  mode: 'from_channel' | 'create' | 'edit';
  sourceChannel?: GatewayChannel | null;
  initialTemplate?: DeviceTemplate | null;
  onSaved: (tpl: DeviceTemplate) => Promise<void>;
}

const DEFAULT_TAG: DeviceTemplateTag = {
  key: 'Value1',
  address: '40001',
  dataType: 'Float',
  unit: '',
  scale: 1,
  offset: 0,
  description: '',
};

export default function SaveTemplateModal({
  open,
  onClose,
  mode,
  sourceChannel,
  initialTemplate,
  onSaved,
}: SaveTemplateModalProps): React.JSX.Element {
  const { t } = useI18n();
  const [name, setName] = useState('');
  const [vendor, setVendor] = useState('');
  const [model, setModel] = useState('');
  const [category, setCategory] = useState(() => t('dev.tpl.defaultCategory'));
  const [protocol, setProtocol] = useState<Protocol>('Modbus TCP');
  const [defaultPortText, setDefaultPortText] = useState('502');
  const [pollMsText, setPollMsText] = useState('1000');
  const [description, setDescription] = useState('');
  const [tags, setTags] = useState<DeviceTemplateTag[]>([{ ...DEFAULT_TAG }]);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    if (!open) return;
    if (mode === 'from_channel' && sourceChannel) {
      setName(t('dev.tpl.stdTemplateName', { name: sourceChannel.name }));
      setVendor('');
      setModel('');
      setCategory(t('dev.tpl.defaultCategory'));
      setProtocol(sourceChannel.protocol as Protocol);
      setDefaultPortText(String(sourceChannel.port));
      setPollMsText(String(sourceChannel.pollIntervalMs));
      setDescription(t('dev.tpl.extractedDesc', { name: sourceChannel.name }));
      return;
    }
    if (initialTemplate) {
      setName(mode === 'create' ? t('dev.tpl.copySuffix', { name: initialTemplate.name }) : initialTemplate.name);
      setVendor(initialTemplate.vendor ?? '');
      setModel(initialTemplate.model ?? '');
      setCategory(initialTemplate.category ?? t('dev.tpl.defaultCategory'));
      setProtocol(initialTemplate.protocol as Protocol);
      setDefaultPortText(String(initialTemplate.defaultPort || 502));
      setPollMsText(String(initialTemplate.pollIntervalMs || 1000));
      setDescription(initialTemplate.description ?? '');
      setTags(initialTemplate.tags.length > 0 ? initialTemplate.tags.map((tg) => ({ ...tg })) : [{ ...DEFAULT_TAG }]);
      return;
    }
    setName('');
    setVendor('');
    setModel('');
    setCategory(t('dev.tpl.defaultCategory'));
    setProtocol('Modbus TCP');
    setDefaultPortText('502');
    setPollMsText('1000');
    setDescription('');
    setTags([{ ...DEFAULT_TAG }]);
  }, [open, mode, sourceChannel, initialTemplate]);

  const updateTagRow = (idx: number, patch: Partial<DeviceTemplateTag>): void => {
    setTags((prev) => prev.map((row, i) => (i === idx ? { ...row, ...patch } : row)));
  };

  const validTagCount = tags.filter((r) => r.key.trim() && r.address.trim()).length;
  const canSubmit =
    Boolean(name.trim()) &&
    !busy &&
    (mode === 'from_channel' ? Boolean(sourceChannel?.id) : validTagCount > 0);

  const submit = async (): Promise<void> => {
    if (!canSubmit) return;
    setBusy(true);
    try {
      if (mode === 'from_channel' && sourceChannel) {
        const saved = await saveChannelAsTemplate(sourceChannel.id, {
          name: name.trim(),
          vendor: vendor.trim(),
          model: model.trim(),
          category: category.trim() || t('dev.tpl.defaultCategory'),
          description: description.trim(),
        });
        await onSaved(saved);
        onClose();
        return;
      }

      const payload = {
        name: name.trim(),
        vendor: vendor.trim(),
        model: model.trim(),
        category: category.trim() || '自定义',
        protocol,
        defaultPort: Number(defaultPortText) || 502,
        pollIntervalMs: Number(pollMsText) || 1000,
        defaultParams: initialTemplate?.defaultParams ?? {},
        description: description.trim(),
        tags: tags
          .filter((r) => r.key.trim() && r.address.trim())
          .map((r) => ({
            ...r,
            key: r.key.trim(),
            address: r.address.trim(),
            unit: (r.unit ?? '').trim(),
            scale: Number(r.scale) || 1,
            offset: Number(r.offset) || 0,
            description: (r.description ?? '').trim(),
          })),
      };
      const saved =
        mode === 'edit' && initialTemplate
          ? await updateTemplate(initialTemplate.id, payload)
          : await createTemplate(payload);
      await onSaved(saved);
      onClose();
    } catch (e) {
      toast(e instanceof Error ? e.message : String(e), false);
    } finally {
      setBusy(false);
    }
  };

  const title =
    mode === 'from_channel'
      ? t('dev.tpl.saveFromChannelTitle')
      : mode === 'edit'
        ? t('dev.tpl.editTemplate')
        : t('dev.tpl.createCustom');

  return (
    <Modal
      open={open}
      onClose={() => {
        if (!busy) onClose();
      }}
      title={
        <span className="inline-flex items-center gap-2">
          <BookMarked className="w-4 h-4 text-violet-600 dark:text-violet-400" />
          {title}
        </span>
      }
      subtitle={mode === 'from_channel' ? t('dev.tpl.saveFromChannelSubtitle') : undefined}
      maxWidthClass={mode === 'from_channel' ? 'max-w-lg' : 'max-w-4xl'}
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
            icon={<Save className="w-3.5 h-3.5" />}
            onClick={() => void submit()}
          >
            {t('common.save')}
          </Button>
        </>
      }
    >
      <div className="space-y-4 text-xs">
        <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
          <div className="sm:col-span-2">
            <label htmlFor="tpl-name" className="block font-semibold text-slate-600 dark:text-slate-300 mb-1">
              {t('dev.tpl.fieldName')}
            </label>
            <input
              id="tpl-name"
              value={name}
              onChange={(e) => setName(e.target.value)}
              className="w-full px-3 py-2 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded-md"
            />
          </div>
          <div>
            <label htmlFor="tpl-vendor" className="block font-semibold text-slate-600 dark:text-slate-300 mb-1">
              {t('dev.tpl.fieldVendor')}
            </label>
            <input
              id="tpl-vendor"
              value={vendor}
              onChange={(e) => setVendor(e.target.value)}
              placeholder="Siemens / Acrel / Fanuc"
              className="w-full px-2.5 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded"
            />
          </div>
          <div>
            <label htmlFor="tpl-model" className="block font-semibold text-slate-600 dark:text-slate-300 mb-1">
              {t('dev.tpl.fieldModel')}
            </label>
            <input
              id="tpl-model"
              value={model}
              onChange={(e) => setModel(e.target.value)}
              placeholder="S7-1500 / AMC72"
              className="w-full px-2.5 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded"
            />
          </div>
          <div>
            <label htmlFor="tpl-cat" className="block font-semibold text-slate-600 dark:text-slate-300 mb-1">
              {t('dev.tpl.fieldCategory')}
            </label>
            <input
              id="tpl-cat"
              value={category}
              onChange={(e) => setCategory(e.target.value)}
              className="w-full px-2.5 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded"
            />
          </div>
          {mode !== 'from_channel' && (
            <div>
              <label htmlFor="tpl-proto" className="block font-semibold text-slate-600 dark:text-slate-300 mb-1">
                {t('dev.field.protocol')}
              </label>
              <select
                id="tpl-proto"
                value={protocol}
                onChange={(e) => {
                  const p = e.target.value as Protocol;
                  setProtocol(p);
                  setDefaultPortText(String(PROTOCOL_CONFIGS[p].defaultPort || 502));
                }}
                className="w-full px-2.5 py-1.5 border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded"
              >
                {Object.values(PROTOCOL_CONFIGS).map((m) => (
                  <option key={m.name} value={m.name}>{m.name}</option>
                ))}
              </select>
            </div>
          )}
          {mode !== 'from_channel' && (
            <>
              <div>
                <label htmlFor="tpl-port" className="block font-semibold text-slate-600 dark:text-slate-300 mb-1">
                  {t('dev.common.port')}
                </label>
                <input
                  id="tpl-port"
                  value={defaultPortText}
                  onChange={(e) => setDefaultPortText(e.target.value)}
                  className="w-full px-2.5 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded font-mono"
                />
              </div>
              <div>
                <label htmlFor="tpl-poll" className="block font-semibold text-slate-600 dark:text-slate-300 mb-1">
                  {t('dev.field.pollInterval')}
                </label>
                <input
                  id="tpl-poll"
                  value={pollMsText}
                  onChange={(e) => setPollMsText(e.target.value)}
                  className="w-full px-2.5 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded font-mono"
                />
              </div>
            </>
          )}
          <div className="sm:col-span-2">
            <label htmlFor="tpl-desc" className="block font-semibold text-slate-600 dark:text-slate-300 mb-1">
              {t('dev.tpl.fieldDesc')}
            </label>
            <input
              id="tpl-desc"
              value={description}
              onChange={(e) => setDescription(e.target.value)}
              className="w-full px-2.5 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded"
            />
          </div>
        </div>

        {mode !== 'from_channel' && (
          <div className="space-y-2">
            <div className="flex items-center justify-between">
              <span className="font-bold text-slate-700 dark:text-slate-200">{t('dev.tpl.editorTagsLabel')}</span>
              <button
                type="button"
                onClick={() => setTags((prev) => [...prev, { ...DEFAULT_TAG, key: `Tag${prev.length + 1}` }])}
                className="inline-flex items-center gap-1 px-2 py-1 text-[11px] font-bold text-indigo-700 dark:text-indigo-300 bg-indigo-50 dark:bg-indigo-500/15 border border-indigo-200 dark:border-indigo-500/40 rounded hover:bg-indigo-100 dark:hover:bg-indigo-500/25"
              >
                <Plus className="w-3 h-3" /> {t('dev.tpl.addRow')}
              </button>
            </div>
            <div className="max-h-64 overflow-y-auto border border-slate-200 dark:border-slate-700 rounded-lg">
              <table className="w-full text-left text-[11px]">
                <thead className="bg-slate-50 dark:bg-slate-800/70 text-slate-500 dark:text-slate-400 border-b border-slate-200 dark:border-slate-700">
                  <tr>
                    <th className="px-2 py-1.5">Key</th>
                    <th className="px-2 py-1.5">{t('dev.col.address')}</th>
                    <th className="px-2 py-1.5">{t('dev.col.type')}</th>
                    <th className="px-2 py-1.5">{t('dev.common.unit')}</th>
                    <th className="px-2 py-1.5">{t('dev.col.scale')}</th>
                    <th className="px-2 py-1.5 w-8" />
                  </tr>
                </thead>
                <tbody className="divide-y divide-slate-100 dark:divide-slate-800">
                  {tags.map((row, idx) => (
                    <tr key={idx}>
                      <td className="p-1.5">
                        <input
                          value={row.key}
                          onChange={(e) => updateTagRow(idx, { key: e.target.value })}
                          className="w-full px-2 py-1 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 text-slate-800 dark:text-slate-100 rounded font-mono"
                        />
                      </td>
                      <td className="p-1.5">
                        <input
                          value={row.address}
                          onChange={(e) => updateTagRow(idx, { address: e.target.value })}
                          className="w-full px-2 py-1 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 text-slate-800 dark:text-slate-100 rounded font-mono"
                        />
                      </td>
                      <td className="p-1.5">
                        <select
                          value={row.dataType}
                          onChange={(e) => updateTagRow(idx, { dataType: e.target.value })}
                          className="w-full px-1.5 py-1 border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-900 text-slate-800 dark:text-slate-100 rounded"
                        >
                          {TAG_DATA_TYPES.map((dt) => (
                            <option key={dt} value={dt}>{dt}</option>
                          ))}
                        </select>
                      </td>
                      <td className="p-1.5">
                        <input
                          value={row.unit ?? ''}
                          onChange={(e) => updateTagRow(idx, { unit: e.target.value })}
                          className="w-20 px-2 py-1 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 text-slate-800 dark:text-slate-100 rounded"
                        />
                      </td>
                      <td className="p-1.5">
                        <input
                          type="number"
                          step="any"
                          value={row.scale}
                          onChange={(e) => updateTagRow(idx, { scale: Number(e.target.value) || 1 })}
                          className="w-20 px-2 py-1 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 text-slate-800 dark:text-slate-100 rounded font-mono"
                        />
                      </td>
                      <td className="p-1.5 text-right">
                        <button
                          type="button"
                          disabled={tags.length <= 1}
                          onClick={() => setTags((prev) => prev.filter((_, i) => i !== idx))}
                          className="p-1 text-slate-400 hover:text-rose-600 disabled:opacity-30"
                        >
                          <Trash2 className="w-3.5 h-3.5" />
                        </button>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </div>
        )}
      </div>
    </Modal>
  );
}
