import React, { useEffect, useRef } from 'react';
import { EditorState, Compartment } from '@codemirror/state';
import {
  EditorView,
  keymap,
  lineNumbers,
  highlightActiveLine,
  highlightActiveLineGutter,
  drawSelection,
  rectangularSelection,
} from '@codemirror/view';
import { defaultKeymap, history, historyKeymap, indentWithTab } from '@codemirror/commands';
import { bracketMatching, indentOnInput, foldGutter, foldKeymap } from '@codemirror/language';
import { javascript } from '@codemirror/lang-javascript';
import { autocompletion, closeBrackets, closeBracketsKeymap, type CompletionContext, type CompletionResult } from '@codemirror/autocomplete';
import { oneDark } from '@codemirror/theme-one-dark';

export interface ScriptTagHint {
  id: string;
  name: string;
  channelName: string;
  dataType: string;
  unit?: string;
}

export interface CodeEditorProps {
  value: string;
  onChange: (next: string) => void;
  readOnly?: boolean;
  tags?: ScriptTagHint[];
  minHeight?: string;
  ariaLabel?: string;
}

const SANDBOX_COMPLETIONS = [
  { label: 'Read', type: 'function', detail: "Read('位号名') → 当前值", apply: "Read('')" },
  { label: 'Write', type: 'function', detail: "Write('位号名', 值) → 写入位号", apply: "Write('', )" },
  { label: 'log', type: 'function', detail: 'log(...args) → 输出台日志', apply: 'log()' },
  { label: 'console.log', type: 'function', detail: 'console.log(...args) → 输出台日志', apply: 'console.log()' },
];

const editorLayoutTheme = EditorView.theme({
  '&': {
    backgroundColor: '#0f172a',
    fontSize: '13px',
    fontFamily: 'ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace',
  },
  '.cm-scroller': {
    overflow: 'auto',
    lineHeight: '1.6',
  },
  '.cm-content': {
    padding: '12px 0',
    minHeight: '280px',
  },
  '.cm-gutters': {
    backgroundColor: '#0f172a',
    borderRight: '1px solid #1e293b',
    color: '#64748b',
    paddingRight: '4px',
  },
  '.cm-activeLineGutter': {
    backgroundColor: 'rgba(99, 102, 241, 0.14)',
    color: '#cbd5e1',
  },
  '.cm-activeLine': {
    backgroundColor: 'rgba(99, 102, 241, 0.08)',
  },
  '&.cm-focused': {
    outline: 'none',
  },
});

export default function CodeEditor({
  value,
  onChange,
  readOnly = false,
  tags = [],
  minHeight = '18rem',
  ariaLabel = 'Edge script code editor',
}: CodeEditorProps): React.JSX.Element {
  const hostRef = useRef<HTMLDivElement | null>(null);
  const viewRef = useRef<EditorView | null>(null);
  const onChangeRef = useRef(onChange);
  const tagsRef = useRef<ScriptTagHint[]>(tags);
  const readOnlyCompartmentRef = useRef(new Compartment());

  onChangeRef.current = onChange;
  tagsRef.current = tags;

  useEffect(() => {
    const host = hostRef.current;
    if (!host) return;

    const sandboxCompletionSource = (context: CompletionContext): CompletionResult | null => {
      // 1) Inside Read('...' or Write('...' -> suggest live tag names from gateway
      const quoteMatch = context.matchBefore(/\b(?:Read|Write)\s*\(\s*['"][^'"]*$/);
      if (quoteMatch) {
        const quoteIdx = Math.max(quoteMatch.text.lastIndexOf("'"), quoteMatch.text.lastIndexOf('"'));
        const from = quoteMatch.from + quoteIdx + 1;
        const options = tagsRef.current.map((tag) => ({
          label: tag.name,
          type: 'variable',
          detail: `${tag.channelName} · ${tag.dataType}${tag.unit ? ` (${tag.unit})` : ''}`,
          boost: 10,
        }));
        return { from, options, validFor: /^[^'"]*$/ };
      }

      // 2) Top-level sandbox API completion
      const word = context.matchBefore(/[A-Za-z_][A-Za-z0-9_.]*/);
      if (!word || (word.from === word.to && !context.explicit)) return null;
      return {
        from: word.from,
        options: SANDBOX_COMPLETIONS,
      };
    };

    const state = EditorState.create({
      doc: value,
      extensions: [
        lineNumbers(),
        highlightActiveLineGutter(),
        highlightActiveLine(),
        history(),
        foldGutter(),
        drawSelection(),
        rectangularSelection(),
        indentOnInput(),
        bracketMatching(),
        closeBrackets(),
        javascript(),
        oneDark,
        editorLayoutTheme,
        autocompletion({
          override: [sandboxCompletionSource],
          activateOnTyping: true,
        }),
        keymap.of([indentWithTab, ...closeBracketsKeymap, ...defaultKeymap, ...historyKeymap, ...foldKeymap]),
        readOnlyCompartmentRef.current.of([
          EditorState.readOnly.of(readOnly),
          EditorView.editable.of(!readOnly),
        ]),
        EditorView.contentAttributes.of({ 'aria-label': ariaLabel }),
        EditorView.updateListener.of((update) => {
          if (update.docChanged) {
            onChangeRef.current(update.state.doc.toString());
          }
        }),
      ],
    });

    const view = new EditorView({ state, parent: host });
    viewRef.current = view;

    return () => {
      view.destroy();
      viewRef.current = null;
    };
  }, [ariaLabel]);

  // Sync external document changes (e.g. switching selected script) without resetting cursor on local typing
  useEffect(() => {
    const view = viewRef.current;
    if (!view) return;
    const current = view.state.doc.toString();
    if (current !== value) {
      view.dispatch({
        changes: { from: 0, to: current.length, insert: value },
      });
    }
  }, [value]);

  // Sync readOnly dynamically
  useEffect(() => {
    const view = viewRef.current;
    if (!view) return;
    view.dispatch({
      effects: readOnlyCompartmentRef.current.reconfigure([
        EditorState.readOnly.of(readOnly),
        EditorView.editable.of(!readOnly),
      ]),
    });
  }, [readOnly]);

  return (
    <div
      ref={hostRef}
      style={{ minHeight }}
      className="w-full bg-slate-900 overflow-hidden [&_.cm-editor]:min-h-[18rem] [&_.cm-editor]:max-h-[26rem]"
    />
  );
}
