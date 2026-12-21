# Incident and vulnerability reporting runbook

**Status:** draft procedure for pre-launch preparation. Not legal advice. Legal review is open.

No in-scope TouchFlows product is on the market today, so no reporting duty is active
now. This procedure must be ready before the first GoHorizon commercial sale, because
reporting duties apply from the first placing on the market. If an open-source steward
role applies, check the separate timeline with legal.

## 1. Trigger

Start this runbook when there is reason to believe that either of these occurred for a
GoHorizon commercial edition placed on the EU market:

- An **actively exploited vulnerability** in the product.
- A **severe incident** that affects the security of the product.

**OPEN (legal):** confirm the definitions and the decision tree with counsel.

## 1a. Decision tree

1. Did an actively exploited vulnerability or severe incident affect a commercial edition placed on the EU market?
   - **No:** record the event, close the report, and review the decision at triage.
   - **Yes:** go to step 2.
2. Did awareness start within the last 24 hours?
   - **Yes:** submit the early warning now. Go to step 3.
   - **No:** submit the late early warning now and record the delay. Go to step 3.
3. Has a corrective or mitigating measure been decided or released?
   - **Yes:** send the main notification if not sent. Plan the final report.
   - **No:** send the main notification within 72 hours of awareness. Continue containment and fix.
4. When is the final report due?
   - **Exploited vulnerability:** within 14 days after a corrective or mitigating measure is available.
   - **Severe incident:** within one month after the 72-hour notification.

## 2. Deadlines

| Event | Deadline | Recipient |
|---|---|---|
| Early warning | within **24 hours** of becoming aware | ENISA Single Reporting Platform and the relevant CSIRT (CSIRT France for France) |
| Main notification | within **72 hours** of becoming aware | ENISA Single Reporting Platform and the relevant CSIRT |
| Final report — exploited vulnerability | within **14 days** after a corrective or mitigating measure is available | ENISA Single Reporting Platform and the relevant CSIRT |
| Final report — severe incident | within **1 month** after the 72-hour notification | ENISA Single Reporting Platform and the relevant CSIRT |

Record the exact time awareness started. Every deadline is measured from that time.

## 3. Contacts and access

| Item | Value | State |
|---|---|---|
| ENISA Single Reporting Platform account | to register | **OPEN (business/engineering)** |
| CSIRT France contact and portal | to record | **OPEN (business/engineering)** |
| Internal incident lead | to assign | **OPEN (business)** |
| Legal contact | to assign | **OPEN (business/legal)** |
| Out-of-hours escalation path | to record | **OPEN (business)** |

## 4. Steps

1. **T+0 — Record awareness.** Write the time, source, reporter and first facts in the
   incident log. Do not wait for a full diagnosis to start the 24-hour clock.
2. **Assess reporting duty.** Decide with the incident lead whether an actively
   exploited vulnerability or severe incident is likely. If unsure, treat it as a
   reportable event and start the early warning.
3. **Contain and investigate.** Limit harm, preserve logs and evidence, and identify
   affected versions and customers. Do not destroy evidence.
4. **T+24h — Early warning.** Submit the early warning on the ENISA Single Reporting
   Platform and to CSIRT France. It can be brief: what happened, suspected cause,
   affected product and versions, and likely impact.
5. **T+72h — Main notification.** Submit the main notification with the information
   known: nature of the threat, affected components, measures taken or planned, and
   customer guidance.
6. **Inform customers.** Tell customers with a supported licence about the issue,
   workaround and fixed version, coordinated with legal.
7. **Fix and verify.** Release and verify the corrective or mitigating measure.
8. **Final report.** Send the final report within 14 days after the corrective measure
   for an exploited vulnerability, or within one month after the 72-hour notification
   for a severe incident.
9. **Close.** Record the outcome, lessons and follow-up actions in the incident log.

## 5. Templates

Fill in the bracketed fields. Keep the submitted text and the submission receipt.

### Early warning (24 hours)

- Product and version(s): [version]
- Time awareness started (UTC): [time]
- Event type: [actively exploited vulnerability / severe incident]
- Summary: [one or two sentences]
- Suspected cause: [cause]
- Impact and affected customers: [summary]
- Immediate measures taken: [measures]
- Contact: [name, role, address]

### Main notification (72 hours)

- Product and version(s): [version]
- Time awareness started (UTC): [time]
- Nature of the threat or incident: [description]
- Affected components and versions: [list]
- Root cause known so far: [cause]
- Measures taken or planned: [measures]
- Customer guidance: [workaround or update]
- Cross-border impact: [yes/no, details]
- Contact: [name, role, address]

### Final report

- Incident reference: [reference]
- Corrective or mitigating measure: [description, fixed version, date]
- Exploitation or impact summary: [summary]
- Remaining risks and recommendations: [summary]
- Contact: [name, role, address]

## 6. Tabletop exercise

Run at least one tabletop exercise with a simulated actively exploited vulnerability
before the first commercial sale. Record the scenario, participants, times met and
changes to this runbook.

**State:** not yet run. **OPEN (business).**
