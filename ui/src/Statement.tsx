import { useEffect, useState } from "react";
import { errorText, getSource } from "./api";
import { Code, type SourceEntry } from "./Code";
import { location, shortCommit } from "./format";
import type { QuestionCitation, QuestionStatement } from "./types";

// Lines is the place a citation names, with its end line.
interface Lines {
  path: string;
  start_line: number;
  end_line: number;
}

function linesOf({
  path,
  start_line = 0,
  end_line = start_line,
}: QuestionCitation): Lines | undefined {
  return path && start_line > 0 ? { path, start_line, end_line } : undefined;
}

// factText names the fact a citation is of, or nothing for lines of a file.
function factText({ kind, label, path, start_line }: QuestionCitation): string {
  if (kind === "file") {
    return "";
  }
  const words = `${kind.replaceAll("_", " ")} ${label ?? ""}`;
  return path && !start_line ? `${words} at ${path}` : words;
}

function CitedCode({
  commit,
  lines,
  fail,
}: {
  commit: string;
  lines: Lines;
  fail: (error: unknown) => boolean;
}) {
  const [source, setSource] = useState<SourceEntry>();
  const { path } = lines;
  useEffect(() => {
    let left = false;
    getSource(commit, path).then(
      (read) => {
        if (!left) {
          setSource({ lines: read });
        }
      },
      (error: unknown) => {
        if (!left && !fail(error)) {
          setSource({ error: errorText(error) });
        }
      },
    );
    return () => {
      left = true;
    };
  }, [commit, path, fail]);
  return (
    <Code
      path={path}
      first={lines.start_line}
      last={lines.end_line}
      place={`At ${shortCommit(commit)}`}
      source={source}
    />
  );
}

// Statement is one statement of a model with the sources it cites, whose code
// opens in place.
export function Statement({
  statement,
  commit,
  fail,
}: {
  statement: QuestionStatement;
  commit: string;
  fail: (error: unknown) => boolean;
}) {
  const [open, setOpen] = useState(-1);
  const shown = statement.cites[open];
  const lines = shown && linesOf(shown);
  return (
    <li className="statement">
      <p className="prewrap">
        {statement.uncited && <span className="strong">Not cited: </span>}
        {statement.text}
      </p>
      {statement.cites.length > 0 && (
        <ul className="cites" aria-label="Sources">
          {statement.cites.map((cite, index) => {
            const place = linesOf(cite);
            const fact = factText(cite);
            return (
              <li key={index} className="caption">
                {fact}
                {place && fact !== "" && " at "}
                {place && (
                  <button
                    type="button"
                    className="link-button mono-small"
                    aria-expanded={open === index}
                    onClick={() => setOpen(open === index ? -1 : index)}
                  >
                    {location(place)}
                  </button>
                )}
              </li>
            );
          })}
        </ul>
      )}
      {lines && (
        <CitedCode key={open} commit={commit} lines={lines} fail={fail} />
      )}
    </li>
  );
}
