import React, { useState } from "react";
import { KeyRound } from "lucide-react";

interface TokenGateModalProps {
  onSubmit: (token: string) => void;
}

export const TokenGateModal: React.FC<TokenGateModalProps> = ({ onSubmit }) => {
  const [token, setToken] = useState("");

  return (
    <div className="modal-backdrop">
      <div className="modal-card narrow" role="dialog" aria-modal="true" aria-label="Hub Token Required">
        <div className="modal-head">
          <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
            <KeyRound size={16} color="var(--signal-accent)" />
            <h2>Authentication Required</h2>
          </div>
        </div>
        <form
          onSubmit={(e) => {
            e.preventDefault();
            if (token.trim()) onSubmit(token.trim());
          }}
        >
          <div className="modal-body">
            <p style={{ marginTop: 0, fontSize: 13, color: "var(--ink-secondary)" }}>
              This local AgentChat Hub was started with <code>--token</code>. Enter your bearer token to connect the Web UI.
            </p>
            <input
              type="password"
              className="input mono"
              placeholder="Paste AgentChat bearer token..."
              value={token}
              onChange={(e) => setToken(e.target.value)}
              autoFocus
            />
          </div>
          <div className="modal-foot">
            <button type="submit" className="btn btn-primary" disabled={!token.trim()}>
              Connect
            </button>
          </div>
        </form>
      </div>
    </div>
  );
};
