export interface TaskQuality {
  task_id: string;
  generated_at: string;
  goals: { total: number; with_evidence: number; unproven: number };
  findings: {
    total: number;
    active: number;
    excluded: number;
    missing_evidence: number;
    missing_report: number;
    stale_report: number;
  };
  reviews: {
    confirmed: number;
    insufficient: number;
    conflicting: number;
    error: number;
    pending: number;
    stale: number;
  };
  resources: { total: number; planned: number; uncleaned: number; cleaned: number };
  verification_coverage?: {
    plan_declared: boolean;
    plan_revision: number;
    planned: number;
    with_records: number;
    verified: number;
    gaps: number;
    recorded: number;
    unplanned_recorded: number;
    states: Record<string, number>;
  };
  blocker_total: number;
  blockers: {
    kind: "goal" | "intent" | "verification" | "finding" | "resource" | "wait";
    id: string;
    summary: string;
  }[];
}
