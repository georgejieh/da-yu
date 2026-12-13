def yu_md_escapes: {"&": "&amp;", "<": "&lt;", ">": "&gt;", "@": "​@​", "\\": "\\\\", "*": "\\*", "_": "\\_", "[": "\\[", "]": "\\]", "(": "\\(", ")": "\\)", "#": "\\#", "!": "\\!", "|": "\\|", "`": "\\`", "~": "\\~"};
def yu_md:
  tostring
  | gsub("\r\n|\n|\r"; " ")
  | gsub("(?<c>[&<>@\\\\*_\\[\\]()#!|`~])"; yu_md_escapes[.c])
  | gsub("(?<=[A-Za-z0-9]):(?=[^ ])"; "​:")
  | gsub("(?<![A-Za-z0-9])(?<w>[Ww][Ww][Ww])\\."; "\(.w)​.");
def yu_md_code:
  tostring
  | if . == "" or test("[`\r\n]") then yu_md else "`" + gsub("\\|"; "\\|") + "`" end;
def yu_reviewdog:
  (.runs[]?.results[]?.message.text) |= (if type == "string" then yu_md else . end)
  | del(.runs[]?.results[]?.message.markdown);
def yu_custom_check: (.ruleId // "") | startswith("custom-check/");
def yu_check_counts:
  . as $outcomes
  | ["passed", "failed", "inconclusive", "could_not_evaluate", "not_applicable"]
  | map(. as $status | ([$outcomes[] | select(.status == $status)] | length) as $count | select($count > 0) | "\($count) \($status | gsub("_"; " "))")
  | join(", ");
def yu_summary:
  .runs[0] as $r
  | [$r.results[]? | select(yu_custom_check | not)] as $findings
  | [$r.results[]? | select(yu_custom_check)] as $checks
  | ($r.properties.yuCustomChecks // [$checks[] | {status: "failed"}]) as $outcomes
  | "## Da Yu review\n\n"
    + "Status: **\($r.properties.yuModelReviewStatus | yu_md)** (run: \($r.properties.yuRunStatus | yu_md), CI disposition: \($r.properties.yuCiDisposition | yu_md)); verified findings: \($findings | length).\n\n"
    + ([$r.invocations[]?.toolExecutionNotifications[]? | "> \(.level | yu_md): \(.message.text | yu_md)\n"] | join(""))
    + "\n"
    + (if ($outcomes | length) > 0 then "Checks: \($outcomes | yu_check_counts).\n\n" else "" end)
    + (if ($checks | length) > 0 then ([$checks[] | "- **\(.level | yu_md)** \("\(.locations[0].physicalLocation.artifactLocation.uri):\(.locations[0].physicalLocation.region.startLine)" | yu_md_code) \(.message.text | yu_md)\n"] | join("")) + "\n" else "" end)
    + ([$findings[] | "- **\(.properties.yuReviewSeverity // .level | yu_md)** \("\(.locations[0].physicalLocation.artifactLocation.uri):\(.locations[0].physicalLocation.region.startLine)" | yu_md_code) \(.message.text | yu_md)\(if .properties.yuFixGuidance then "\n  - Unverified model guidance: \(.properties.yuFixGuidance | yu_md)" else "" end)\(if .properties.yuSeverityNote then "\n  - Severity: the host lowered the level from \(.properties.yuSeverityNote.from | yu_md) to \(.properties.yuSeverityNote.to | yu_md) (\(.properties.yuSeverityNote.reason | yu_md))" else "" end)\n"] | join(""))
    + "\n_The review is bounded and is not a clearance. Fix guidance is model text the verifier did not check._\n";
