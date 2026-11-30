import { Fragment, type ReactNode } from 'react';

// A small Markdown renderer for specs and agent answers: headings, lists
// (nested by indentation), tables, paragraphs, **bold**, *italic*, `code`.
// It builds React elements, never HTML strings, so text can't inject markup.

function inline(text: string): ReactNode[] {
  const parts = text.split(/(\*\*[^*]+\*\*|`[^`]+`|\*[^*\s][^*]*\*)/g);
  return parts.map((part, i) => {
    if (part.startsWith('**') && part.endsWith('**')) return <strong key={i}>{inline(part.slice(2, -2))}</strong>;
    if (part.startsWith('`') && part.endsWith('`')) return <code key={i}>{part.slice(1, -1)}</code>;
    if (part.length > 2 && part.startsWith('*') && part.endsWith('*')) return <em key={i}>{inline(part.slice(1, -1))}</em>;
    return <Fragment key={i}>{part}</Fragment>;
  });
}

interface ListItem {
  indent: number;
  ordered: boolean;
  text: string;
}

const LIST_ITEM = /^(\s*)([-*+]|\d+[.)])\s+(.*)$/;

function renderList(items: ListItem[], key: string): ReactNode {
  // Group consecutive items by indentation into nested lists.
  const out: ReactNode[] = [];
  let i = 0;
  const base = items[0].indent;
  while (i < items.length) {
    const item = items[i];
    const children: ListItem[] = [];
    let j = i + 1;
    while (j < items.length && items[j].indent > base) children.push(items[j++]);
    out.push(
      <li key={i}>
        {inline(item.text)}
        {children.length > 0 && renderList(children, `${key}-${i}`)}
      </li>,
    );
    i = j;
  }
  return items[0].ordered ? <ol key={key}>{out}</ol> : <ul key={key}>{out}</ul>;
}

function renderTable(rows: string[], key: string): ReactNode {
  const cells = (row: string) => row.trim().replace(/^\||\|$/g, '').split('|').map((c) => c.trim());
  const [head, , ...body] = rows;
  return (
    <div className="md-table" key={key}>
      <table>
        <thead>
          <tr>{cells(head).map((c, i) => <th key={i}>{inline(c)}</th>)}</tr>
        </thead>
        <tbody>
          {body.map((r, i) => (
            <tr key={i}>{cells(r).map((c, j) => <td key={j}>{inline(c)}</td>)}</tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

export function Markdown({ text }: { text: string }) {
  const lines = text.replace(/\r\n/g, '\n').split('\n');
  const blocks: ReactNode[] = [];
  let i = 0;

  while (i < lines.length) {
    const line = lines[i];
    const key = `b${i}`;

    if (!line.trim()) {
      i++;
    } else if (/^#{1,4}\s/.test(line)) {
      const level = line.match(/^#+/)![0].length;
      const content = inline(line.replace(/^#+\s*/, ''));
      blocks.push(
        level === 1 ? <h1 key={key}>{content}</h1> : level === 2 ? <h2 key={key}>{content}</h2> : <h3 key={key}>{content}</h3>,
      );
      i++;
    } else if (LIST_ITEM.test(line)) {
      const items: ListItem[] = [];
      while (i < lines.length && (LIST_ITEM.test(lines[i]) || (lines[i].startsWith('  ') && lines[i].trim() && items.length))) {
        const m = lines[i].match(LIST_ITEM);
        if (m) items.push({ indent: m[1].length, ordered: /\d/.test(m[2]), text: m[3] });
        else items[items.length - 1].text += ' ' + lines[i].trim();
        i++;
      }
      blocks.push(renderList(items, key));
    } else if (line.trim().startsWith('|') && lines[i + 1]?.trim().match(/^\|?\s*:?-{2,}/)) {
      const rows: string[] = [];
      while (i < lines.length && lines[i].trim().startsWith('|')) rows.push(lines[i++]);
      blocks.push(renderTable(rows, key));
    } else {
      const para: string[] = [];
      while (i < lines.length && lines[i].trim() && !/^#{1,4}\s/.test(lines[i]) && !LIST_ITEM.test(lines[i])) {
        para.push(lines[i++].trim());
      }
      blocks.push(<p key={key}>{inline(para.join(' '))}</p>);
    }
  }
  return <div className="markdown">{blocks}</div>;
}
