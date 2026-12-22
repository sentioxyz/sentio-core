import { defineConfig } from 'tsup'

export default defineConfig({
  entry: ['src/index.ts'],
  format: ['esm', 'cjs'],
  // TypeScript 7 has no compiler API for tsup to emit declarations with: see tsdown.config.mts.
  dts: false,
  sourcemap: true,
  external: ['react', 'react-dom', '@sentio/ui-core', 'echarts', 'zrender']
})
