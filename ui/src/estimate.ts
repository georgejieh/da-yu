import { estimateCalls } from "./api";
import { useNewest, type Newest } from "./jobs";
import type { CurrentReview, Estimate, EstimateRequest } from "./types";

// sameSettings reports whether two requests ask for the same review, so that
// the estimate of one holds for the other.
export function sameSettings(
  one: EstimateRequest,
  two: EstimateRequest,
): boolean {
  const settings = (request: EstimateRequest) =>
    JSON.stringify([
      request.path ?? "",
      request.checks ?? "",
      request.note ?? "",
      request.max_units ?? 0,
      request.max_cost_micro_usd ?? null,
      request.fresh ?? false,
    ]);
  return settings(one) === settings(two);
}

// codebaseRequest is the codebase review that current runs, as it was
// estimated, or undefined for a review of a change. When yu ui no longer has
// the estimate, the cap is the one the review started with.
export async function codebaseRequest({
  request,
}: CurrentReview): Promise<EstimateRequest | undefined> {
  if (request?.kind !== "codebase") {
    return undefined;
  }
  const kept = await estimateCalls.list().catch(() => []);
  const { path, checks, note, max_units, max_cost_micro_usd, fresh } = request;
  return (
    kept.find((estimate) => estimate.result?.id === request.estimate_id)
      ?.request ?? { path, checks, note, max_units, max_cost_micro_usd, fresh }
  );
}

// Estimates is the newest estimate of a codebase review in this session.
export type Estimates = Newest<Estimate, EstimateRequest>;

export function useEstimate(
  enabled: boolean,
  fail: (error: unknown) => boolean,
): Estimates {
  return useNewest(enabled, fail, estimateCalls, "this estimate");
}
