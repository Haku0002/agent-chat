import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";
import path from "node:path";

export default defineConfig({
  plugins: [react()],
  build: {
    outDir: path.resolve(__dirname, "../internal/webui/dist"),
    emptyOutDir: true,
    sourcemap: false,
    chunkSizeWarningLimit: 1200,
  },
  server: {
    port: 5173,
    proxy: {
      "/api": "http://127.0.0.1:47291",
      "/healthz": "http://127.0.0.1:47291",
      "/mcp": "http://127.0.0.1:47291",
      "/ws": {
        target: "ws://127.0.0.1:47291",
        ws: true,
      },
    },
  },
});
