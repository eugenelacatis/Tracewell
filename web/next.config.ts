import type { NextConfig } from "next";

const nextConfig: NextConfig = {
  // Emits .next/standalone: a minimal server.js plus only the node_modules it needs, for Docker.
  output: "standalone",
};

export default nextConfig;
