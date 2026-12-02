import React, { useMemo, useState } from "react";
import {
  Ban,
  Check,
  CheckCircle2,
  ClipboardList,
  CornerDownRight,
  Send,
  Sparkles,
} from "lucide-react";
import {
  type Question,
  type QuestionItemAnswer,
} from "../types/domain";

interface QuestionCardProps {
  question: Question;
  onSubmitAnswer: (
    questionId: string,
    answers: QuestionItemAnswer[],
    note: string,
  ) => Promise<void>;
  onCancelQuestion: (questionId: string) => Promise<void>;
  onJumpToSeq: (seq: number) => void;
}

export const QuestionCard: React.FC<QuestionCardProps> = React.memo(({
  question,
  onSubmitAnswer,
  onCancelQuestion,
  onJumpToSeq,
}) => {
  const [selectedByQ, setSelectedByQ] = useState<Record<string, string[]>>({});
  const [customByQ, setCustomByQ] = useState<Record<string, string>>({});
  const [note, setNote] = useState("");
  const [submitting, setSubmitting] = useState(false);

  const isOpen = question.status === "open";
  const isAnswered = question.status === "answered";

  const unansweredCount = useMemo(() => {
    if (!isOpen) return 0;
    let missing = 0;
    for (const item of question.items) {
      const sel = selectedByQ[item.id] ?? [];
      const custom = (customByQ[item.id] ?? "").trim();
      if (sel.length === 0 && custom.length === 0) {
        missing += 1;
      }
    }
    return missing;
  }, [isOpen, question.items, selectedByQ, customByQ]);

  const toggleOption = (qId: string, optId: string, multi: boolean) => {
    if (!isOpen || submitting) return;
    setSelectedByQ((prev) => {
      const cur = prev[qId] ?? [];
      if (multi) {
        const exists = cur.includes(optId);
        return {
          ...prev,
          [qId]: exists ? cur.filter((id) => id !== optId) : [...cur, optId],
        };
      }
      if (cur.length === 1 && cur[0] === optId) {
        return { ...prev, [qId]: [] };
      }
      return { ...prev, [qId]: [optId] };
    });
  };

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!isOpen || submitting || unansweredCount > 0) return;
    const answers: QuestionItemAnswer[] = question.items.map((item) => ({
      question_id: item.id,
      selected_option_ids: selectedByQ[item.id] ?? [],
      custom_text: (customByQ[item.id] ?? "").trim() || undefined,
    }));
    setSubmitting(true);
    try {
      await onSubmitAnswer(question.id, answers, note.trim());
    } finally {
      setSubmitting(false);
    }
  };

  const handleCancel = async () => {
    if (!isOpen || submitting) return;
    setSubmitting(true);
    try {
      await onCancelQuestion(question.id);
    } finally {
      setSubmitting(false);
    }
  };

  const answerByQID = useMemo(() => {
    const map = new Map<string, QuestionItemAnswer>();
    for (const ans of question.answers ?? []) {
      map.set(ans.question_id, ans);
    }
    return map;
  }, [question.answers]);

  return (
    <div
      className={[
        "q-card",
        isOpen ? "q-card-open" : "",
        isAnswered ? "q-card-answered" : "",
        question.status === "cancelled" ? "q-card-cancelled" : "",
      ]
        .filter(Boolean)
        .join(" ")}
      data-question-id={question.id}
      data-question-status={question.status}
    >
      <div className="q-card-head">
        <div className="q-card-title-row">
          <span className="q-kind-badge">
            <ClipboardList size={12} />
            <span>互动问卷</span>
          </span>
          <span className="q-card-title">{question.title}</span>
        </div>
        <div className="q-card-status">
          {isOpen && (
            <span className="q-status-pill open">
              <span className="q-pulse-dot" />
              <span>待回答</span>
            </span>
          )}
          {isAnswered && (
            <span className="q-status-pill answered">
              <CheckCircle2 size={12} />
              <span>已回答{question.answered_by ? ` · ${question.answered_by}` : ""}</span>
            </span>
          )}
          {question.status === "cancelled" && (
            <span className="q-status-pill cancelled">
              <Ban size={12} />
              <span>已忽略</span>
            </span>
          )}
        </div>
      </div>

      {question.description && (
        <div className="q-card-desc">{question.description}</div>
      )}

      {isOpen ? (
        <form className="q-form" onSubmit={(e) => void handleSubmit(e)}>
          {question.items.map((item, idx) => {
            const selected = selectedByQ[item.id] ?? [];
            const customVal = customByQ[item.id] ?? "";
            return (
              <div key={item.id} className="q-item">
                <div className="q-item-prompt">
                  <span className="q-item-num mono">{idx + 1}.</span>
                  <span>{item.prompt}</span>
                  <span className="q-mode-tag">
                    {item.multi_select ? "多选" : "单选"}
                  </span>
                </div>

                {item.options.length > 0 && (
                  <div className="q-options" role={item.multi_select ? "group" : "radiogroup"} aria-label={item.prompt}>
                    {item.options.map((opt) => {
                      const active = selected.includes(opt.id);
                      return (
                        <button
                          key={opt.id}
                          type="button"
                          className={active ? "q-option selected" : "q-option"}
                          aria-pressed={active}
                          disabled={submitting}
                          onClick={() => toggleOption(item.id, opt.id, Boolean(item.multi_select))}
                        >
                          <span className={item.multi_select ? "q-check box" : "q-check radio"} aria-hidden="true">
                            {active && <Check size={11} strokeWidth={2.8} />}
                          </span>
                          <span className="q-option-body">
                            <span className="q-option-label-row">
                              <span className="q-option-label">{opt.label}</span>
                              {opt.recommended && (
                                <span className="q-rec-badge">
                                  <Sparkles size={10} />
                                  <span>推荐</span>
                                </span>
                              )}
                            </span>
                            {opt.description && (
                              <span className="q-option-desc">{opt.description}</span>
                            )}
                          </span>
                        </button>
                      );
                    })}
                  </div>
                )}

                {item.allow_custom && (
                  <div className="q-custom-row">
                    <input
                      type="text"
                      className="q-custom-input"
                      value={customVal}
                      disabled={submitting}
                      placeholder="其他 / 自定义回答（可选，直接输入即可提交）..."
                      onChange={(e) =>
                        setCustomByQ((prev) => ({ ...prev, [item.id]: e.target.value }))
                      }
                    />
                  </div>
                )}
              </div>
            );
          })}

          <div className="q-footer">
            <input
              type="text"
              className="q-note-input"
              value={note}
              disabled={submitting}
              placeholder="补充说明（可选）..."
              onChange={(e) => setNote(e.target.value)}
            />
            <div className="q-footer-actions">
              <button
                type="button"
                className="btn q-cancel-btn"
                disabled={submitting}
                onClick={() => void handleCancel()}
              >
                忽略
              </button>
              <button
                type="submit"
                className="btn btn-primary q-submit-btn"
                disabled={submitting || unansweredCount > 0}
              >
                <Send size={12} />
                <span>
                  {submitting
                    ? "提交中..."
                    : unansweredCount > 0
                      ? `提交回答（还差 ${unansweredCount} 题）`
                      : "提交回答"}
                </span>
              </button>
            </div>
          </div>
        </form>
      ) : (
        <div className="q-summary">
          {question.items.map((item, idx) => {
            const ans = answerByQID.get(item.id);
            const labels = ans?.selected_labels ?? [];
            const custom = ans?.custom_text ?? "";
            return (
              <div key={item.id} className="q-summary-row">
                <div className="q-summary-prompt">
                  <span className="mono">{idx + 1}.</span> {item.prompt}
                </div>
                {isAnswered && (
                  <div className="q-summary-choices">
                    {labels.map((lbl, i) => (
                      <span key={`${item.id}-${i}`} className="q-choice-chip">
                        <Check size={11} />
                        <span>{lbl}</span>
                      </span>
                    ))}
                    {custom && (
                      <span className="q-choice-chip custom">
                        <span>自定义：{custom}</span>
                      </span>
                    )}
                  </div>
                )}
              </div>
            );
          })}
          {question.answer_note && (
            <div className="q-summary-note">补充说明：{question.answer_note}</div>
          )}
          {question.answer_seq !== undefined && (
            <button
              type="button"
              className="q-jump-reply"
              onClick={() => onJumpToSeq(question.answer_seq!)}
            >
              <CornerDownRight size={12} />
              <span>查看回复消息 #{question.answer_seq}</span>
            </button>
          )}
        </div>
      )}
    </div>
  );
});
