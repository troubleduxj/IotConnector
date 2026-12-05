import React, { useEffect, useState } from 'react';
import { SlidersHorizontal, Save } from 'lucide-react';
import { updateTagsBatch, type BatchUpdateTagsRequest } from '../../api';
import { Modal, Button } from '../../components/ui';
import { TAG_DATA_TYPES } from '../../utils/csv';
import { useI18n } from '../../i18n';
import { toast } from '../../components/Toast';

export interface BatchEditTagsModalProps {
  open: boolean;
  onClose: () => void;
  tagIds: string[];
  onUpdated: (updatedCount: number) => Promise<void>;
}

export default function BatchEditTagsModal({
  open,
  onClose,
  tagIds,
  onUpdated,
}: BatchEditTagsModalProps): React.JSX.Element {
  const { t } = useI18n();
  const [enableType, setEnableType] = useState(false);
  const [dataType, setDataType] = useState('Float');
  const [enableUnit, setEnableUnit] = useState(false);
  const [unit, setUnit] = useState('');
  const [enableScale, setEnableScale] = useState(false);
  const [scaleText, setScaleText] = useState('1');
  const [enableOffset, setEnableOffset] = useState(false);
  const [offsetText, setOffsetText] = useState('0');
  const [enableRange, setEnableRange] = useState(false);
  const [engMinText, setEngMinText] = useState('');
  const [engMaxText, setEngMaxText] = useState('');
  const [enableDesc, setEnableDesc] = useState(false);
  const [description, setDescription] = useState('');
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    if (open) {
      setEnableType(false);
      setDataType('Float');
      setEnableUnit(false);
      setUnit('');
      setEnableScale(false);
      setScaleText('1');
      setEnableOffset(false);
      setOffsetText('0');
      setEnableRange(false);
      setEngMinText('');
      setEngMaxText('');
      setEnableDesc(false);
      setDescription('');
    }
  }, [open]);

  const anyEnabled = enableType || enableUnit || enableScale || enableOffset || enableRange || enableDesc;

  const submit = async (): Promise<void> => {
    if (!anyEnabled || tagIds.length === 0 || busy) return;
    const patch: BatchUpdateTagsRequest['patch'] = {};
    if (enableType) patch.dataType = dataType;
    if (enableUnit) patch.unit = unit.trim();
    if (enableScale) {
      const s = Number(scaleText);
      if (!Number.isFinite(s) || s === 0) {
        toast(t('dev.tags.batchBadNumber'), false);
        return;
      }
      patch.scale = s;
    }
    if (enableOffset) {
      const o = Number(offsetText);
      if (!Number.isFinite(o)) {
        toast(t('dev.tags.batchBadNumber'), false);
        return;
      }
      patch.offset = o;
    }
    if (enableRange) {
      if (engMinText.trim() === '') {
        patch.engMin = null;
      } else {
        const v = Number(engMinText);
        if (!Number.isFinite(v)) {
          toast(t('dev.tags.batchBadNumber'), false);
          return;
        }
        patch.engMin = v;
      }
      if (engMaxText.trim() === '') {
        patch.engMax = null;
      } else {
        const v = Number(engMaxText);
        if (!Number.isFinite(v)) {
          toast(t('dev.tags.batchBadNumber'), false);
          return;
        }
        patch.engMax = v;
      }
    }
    if (enableDesc) patch.description = description.trim();

    setBusy(true);
    try {
      const res = await updateTagsBatch({ tagIds, patch });
      await onUpdated(res.updatedCount);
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
          <SlidersHorizontal className="w-4 h-4 text-indigo-600 dark:text-indigo-400" />
          {t('dev.tags.batchEditTitle', { n: tagIds.length })}
        </span>
      }
      subtitle={t('dev.tags.batchEditSubtitle')}
      maxWidthClass="max-w-lg"
      footer={
        <>
          <Button variant="secondary" size="sm" onClick={onClose} disabled={busy}>
            {t('common.cancel')}
          </Button>
          <Button
            variant="primary"
            size="sm"
            loading={busy}
            disabled={!anyEnabled || busy}
            icon={<Save className="w-3.5 h-3.5" />}
            onClick={() => void submit()}
          >
            {t('dev.tags.batchEditApply', { n: tagIds.length })}
          </Button>
        </>
      }
    >
      <div className="space-y-3 text-xs">
        <div className="flex items-center gap-3 p-2.5 rounded-lg border border-slate-200 dark:border-slate-700 bg-slate-50/70 dark:bg-slate-800/50">
          <label className="inline-flex items-center gap-2 w-28 shrink-0 font-semibold text-slate-700 dark:text-slate-200 cursor-pointer">
            <input type="checkbox" checked={enableType} onChange={(e) => setEnableType(e.target.checked)} className="rounded text-indigo-600" />
            {t('dev.field.dataType')}
          </label>
          <select
            disabled={!enableType}
            value={dataType}
            onChange={(e) => setDataType(e.target.value)}
            aria-label={t('dev.field.dataType')}
            className="flex-1 px-2.5 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 text-slate-800 dark:text-slate-100 rounded disabled:opacity-45"
          >
            {TAG_DATA_TYPES.map((dt) => (
              <option key={dt} value={dt}>{dt}</option>
            ))}
          </select>
        </div>

        <div className="flex items-center gap-3 p-2.5 rounded-lg border border-slate-200 dark:border-slate-700 bg-slate-50/70 dark:bg-slate-800/50">
          <label className="inline-flex items-center gap-2 w-28 shrink-0 font-semibold text-slate-700 dark:text-slate-200 cursor-pointer">
            <input type="checkbox" checked={enableUnit} onChange={(e) => setEnableUnit(e.target.checked)} className="rounded text-indigo-600" />
            {t('dev.common.unit')}
          </label>
          <input
            type="text"
            disabled={!enableUnit}
            value={unit}
            onChange={(e) => setUnit(e.target.value)}
            placeholder="°C / V / A / rpm"
            aria-label={t('dev.common.unit')}
            className="flex-1 px-2.5 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 text-slate-800 dark:text-slate-100 rounded disabled:opacity-45"
          />
        </div>

        <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
          <div className="flex items-center gap-2.5 p-2.5 rounded-lg border border-slate-200 dark:border-slate-700 bg-slate-50/70 dark:bg-slate-800/50">
            <label className="inline-flex items-center gap-2 shrink-0 font-semibold text-slate-700 dark:text-slate-200 cursor-pointer">
              <input type="checkbox" checked={enableScale} onChange={(e) => setEnableScale(e.target.checked)} className="rounded text-indigo-600" />
              {t('dev.field.scale')}
            </label>
            <input
              type="text"
              inputMode="decimal"
              disabled={!enableScale}
              value={scaleText}
              onChange={(e) => setScaleText(e.target.value)}
              aria-label={t('dev.field.scale')}
              className="w-full px-2.5 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 text-slate-800 dark:text-slate-100 rounded font-mono disabled:opacity-45"
            />
          </div>
          <div className="flex items-center gap-2.5 p-2.5 rounded-lg border border-slate-200 dark:border-slate-700 bg-slate-50/70 dark:bg-slate-800/50">
            <label className="inline-flex items-center gap-2 shrink-0 font-semibold text-slate-700 dark:text-slate-200 cursor-pointer">
              <input type="checkbox" checked={enableOffset} onChange={(e) => setEnableOffset(e.target.checked)} className="rounded text-indigo-600" />
              {t('dev.field.offset')}
            </label>
            <input
              type="text"
              inputMode="decimal"
              disabled={!enableOffset}
              value={offsetText}
              onChange={(e) => setOffsetText(e.target.value)}
              aria-label={t('dev.field.offset')}
              className="w-full px-2.5 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 text-slate-800 dark:text-slate-100 rounded font-mono disabled:opacity-45"
            />
          </div>
        </div>

        <div className="p-2.5 rounded-lg border border-slate-200 dark:border-slate-700 bg-slate-50/70 dark:bg-slate-800/50 space-y-2">
          <label className="inline-flex items-center gap-2 font-semibold text-slate-700 dark:text-slate-200 cursor-pointer">
            <input type="checkbox" checked={enableRange} onChange={(e) => setEnableRange(e.target.checked)} className="rounded text-indigo-600" />
            {t('dev.tags.batchRangeLabel')}
          </label>
          <div className="grid grid-cols-2 gap-2.5">
            <input
              type="text"
              inputMode="decimal"
              disabled={!enableRange}
              value={engMinText}
              onChange={(e) => setEngMinText(e.target.value)}
              placeholder={t('dev.field.engMin')}
              aria-label={t('dev.field.engMin')}
              className="px-2.5 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 text-slate-800 dark:text-slate-100 rounded font-mono disabled:opacity-45"
            />
            <input
              type="text"
              inputMode="decimal"
              disabled={!enableRange}
              value={engMaxText}
              onChange={(e) => setEngMaxText(e.target.value)}
              placeholder={t('dev.field.engMax')}
              aria-label={t('dev.field.engMax')}
              className="px-2.5 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 text-slate-800 dark:text-slate-100 rounded font-mono disabled:opacity-45"
            />
          </div>
        </div>

        <div className="flex items-center gap-3 p-2.5 rounded-lg border border-slate-200 dark:border-slate-700 bg-slate-50/70 dark:bg-slate-800/50">
          <label className="inline-flex items-center gap-2 w-28 shrink-0 font-semibold text-slate-700 dark:text-slate-200 cursor-pointer">
            <input type="checkbox" checked={enableDesc} onChange={(e) => setEnableDesc(e.target.checked)} className="rounded text-indigo-600" />
            {t('dev.field.description')}
          </label>
          <input
            type="text"
            disabled={!enableDesc}
            value={description}
            onChange={(e) => setDescription(e.target.value)}
            aria-label={t('dev.field.description')}
            className="flex-1 px-2.5 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 text-slate-800 dark:text-slate-100 rounded disabled:opacity-45"
          />
        </div>
      </div>
    </Modal>
  );
}
