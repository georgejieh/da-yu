import { Skeleton } from "./parts";

// context is how many lines show around a finding's lines.
const context = 3;

// SourceEntry is a file as it was read: its lines, why it could not be read,
// or neither while it is read.
export interface SourceEntry {
  lines?: string[];
  error?: string;
}

// Code shows lines first to last of a file, with the lines around them. place
// says which version of the file it is.
export function Code({
  path,
  first,
  last,
  place,
  source,
}: {
  path: string;
  first: number;
  last: number;
  place: string;
  source: SourceEntry | undefined;
}) {
  let body;
  if (first < 1) {
    body = (
      <p className="code-note muted">
        This finding does not point to specific lines.
      </p>
    );
  } else if (source?.error !== undefined) {
    body = (
      <p className="code-note muted">
        The code cannot be shown: {source.error}
      </p>
    );
  } else if (source?.lines === undefined) {
    body = (
      <div className="code-note">
        <Skeleton label="Reading the code…" lines={4} />
      </div>
    );
  } else {
    const lines = source.lines;
    const start = Math.max(first - context, 1);
    const end = Math.min(last + context, lines.length);
    const numbers: number[] = [];
    for (let number = start; number <= end; number++) {
      numbers.push(number);
    }
    body =
      numbers.length === 0 ? (
        <p className="code-note muted">The file has no line {first}.</p>
      ) : (
        <div
          className="code-scroll"
          tabIndex={0}
          role="region"
          aria-label={`Code of ${path}`}
        >
          <div className="code-lines">
            {numbers.map((number) => {
              const hit = number >= first && number <= last;
              return (
                <div
                  key={number}
                  className={hit ? "code-line is-hit" : "code-line"}
                  data-line={number}
                >
                  <span className="code-number">{number}</span>
                  <span className="code-text">{lines[number - 1]}</span>
                </div>
              );
            })}
          </div>
        </div>
      );
  }
  return (
    <section className="code" aria-label="Code" data-align="detail">
      <div className="code-head">
        <span className="mono-small">{path}</span>
        <span>
          {place} · {first === last ? "line" : "lines"} {first}
          {last > first ? `-${last}` : ""} highlighted
        </span>
      </div>
      {body}
    </section>
  );
}
