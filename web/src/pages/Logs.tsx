import { useCallback, useEffect, useRef, useState } from "react";
import { clearLogs, formatTime, loadLogs } from "../api";
import { Empty, Section } from "../components";
import { useI18n } from "../i18n";
import type { ClientError, LogSnapshot } from "../types";

const LEVELS = ["", "error", "warn", "info", "debug"] as const;
const EVENTS = ["", "plugin", "request", "compression", "management", "logger", "guard"] as const;

export function LogsPage({ active, clientErrors }: { active: boolean; clientErrors: ClientError[] }) {
  const { t } = useI18n();
  const [level, setLevel] = useState<(typeof LEVELS)[number]>("");
  const [event, setEvent] = useState<(typeof EVENTS)[number]>("");
  const [snapshot, setSnapshot] = useState<LogSnapshot | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const inFlight = useRef(false);
  const refreshPending = useRef(false);
  const generation = useRef(0);

  const refresh = useCallback(async () => {
    if (!active) return;
    if (inFlight.current) {
      refreshPending.current = true;
      return;
    }
    inFlight.current = true;
    const current = ++generation.current;
    setBusy(true);
    try {
      const next = await loadLogs({ limit: 100, level, event });
      if (current === generation.current) {
        setSnapshot(next);
        setError("");
      }
    } catch (err) {
      if (current === generation.current) setError(err instanceof Error ? err.message : String(err));
    } finally {
      inFlight.current = false;
      setBusy(false);
      if (refreshPending.current && active) {
        refreshPending.current = false;
        void refresh();
      }
    }
  }, [active, event, level]);

  useEffect(() => {
    if (!active) return;
    void refresh();
    const timer = window.setInterval(() => void refresh(), 2000);
    return () => window.clearInterval(timer);
  }, [active, refresh]);

  const clear = async () => {
    setBusy(true);
    try {
      await clearLogs();
      setSnapshot((previous) => previous ? { ...previous, logs: [], oldest_seq: 0, newest_seq: 0 } : previous);
      await refresh();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <>
      <Section title={t("logs.title")} hint={t("logs.hint")} actions={(
        <div className="input-row">
          <button type="button" className="btn btn-quiet" onClick={() => void refresh()} disabled={busy}>{t("logs.refresh")}</button>
          <button type="button" className="btn btn-danger" onClick={() => void clear()} disabled={busy}>{t("logs.clear")}</button>
        </div>
      )}>
        <div className="control-row control-row-inline">
          <label className="field">
            <span className="field-label">{t("logs.level")}</span>
            <select value={level} onChange={(e) => setLevel(e.target.value as (typeof LEVELS)[number])}>
              {LEVELS.map((value) => <option key={value} value={value}>{value || t("logs.all")}</option>)}
            </select>
          </label>
          <label className="field">
            <span className="field-label">{t("logs.event")}</span>
            <select value={event} onChange={(e) => setEvent(e.target.value as (typeof EVENTS)[number])}>
              {EVENTS.map((value) => <option key={value} value={value}>{value || t("logs.all")}</option>)}
            </select>
          </label>
        </div>
        {error ? <div className="inline-error">{error}</div> : null}
        {snapshot ? (
          <div className="setting-help mono">
            {t("logs.health", { evicted: snapshot.evicted, dropped: snapshot.dropped, format: snapshot.format_errors, stdout: snapshot.stdout_errors })}
          </div>
        ) : null}
      </Section>

      <Section title={t("logs.server.title")} hint={t("logs.server.hint")}>
        {!snapshot || snapshot.logs.length === 0 ? <Empty>{t("logs.empty")}</Empty> : (
          <div className="table-wrap">
            <table>
              <thead><tr><th>{t("logs.time")}</th><th>{t("logs.level")}</th><th>{t("logs.event")}</th><th>{t("logs.context")}</th><th>{t("logs.fields")}</th></tr></thead>
              <tbody>{snapshot.logs.map((entry) => (
                <tr key={entry.seq}>
                  <td className="mono">{formatTime(entry.time)}</td>
                  <td><span className={`mono lamp-text-${entry.level}`}>{entry.level}</span></td>
                  <td className="mono">{entry.event}</td>
                  <td className="mono">{[entry.request_id, entry.trace_id, entry.model, entry.source_format, entry.to_format].filter(Boolean).join(" · ") || "—"}</td>
                  <td className="mono">{entry.fields ? JSON.stringify(entry.fields) : "—"}</td>
                </tr>
              ))}</tbody>
            </table>
          </div>
        )}
      </Section>

      <Section title={t("logs.client.title")} hint={t("logs.client.hint")}>
        {clientErrors.length === 0 ? <Empty>{t("logs.client.empty")}</Empty> : (
          <div className="table-wrap">
            <table>
              <thead><tr><th>{t("logs.time")}</th><th>{t("logs.method")}</th><th>{t("logs.path")}</th><th>{t("logs.status")}</th><th>{t("logs.message")}</th></tr></thead>
              <tbody>{clientErrors.map((entry, index) => <tr key={`${entry.time}-${index}`}><td className="mono">{formatTime(entry.time)}</td><td className="mono">{entry.method}</td><td className="mono">{entry.path}</td><td className="mono">{entry.status ?? "—"}</td><td>{entry.message}</td></tr>)}</tbody>
            </table>
          </div>
        )}
      </Section>
    </>
  );
}
