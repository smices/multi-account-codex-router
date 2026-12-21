import adapter from '@sveltejs/adapter-static';
export default {
  kit: {
    adapter: adapter(),
    version: { name: 'local' },
    output: { bundleStrategy: 'inline' },
  },
};
