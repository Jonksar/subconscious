const katex = require('katex'), fs = require('fs');
const [src, out] = process.argv.slice(2);
let html = fs.readFileSync(src, 'utf8');
// Drop the CDN tags: formulas become static MathML.
html = html.replace(/<link rel="stylesheet" href="https:\/\/cdn\.jsdelivr[^>]*>\n/, '')
  .replace(/<script defer src="https:\/\/cdn\.jsdelivr[^]*?<\/script>\n/g, '');
const [head, ...rest] = html.split('<body>');
let body = rest.join('<body>');
const [content, scripts] = body.split('<script>');
let n = 0;
const r = (tex, display) => { n++; return katex.renderToString(tex.replace(/&lt;/g,'<').replace(/&gt;/g,'>').replace(/&amp;/g,'&'), { output: 'mathml', displayMode: display, throwOnError: true }); };
let done = content.replace(/\$\$([\s\S]+?)\$\$/g, (_, t) => r(t, true)).replace(/\\\(([\s\S]+?)\\\)/g, (_, t) => r(t, false));
fs.writeFileSync(out, head + '<body>' + done + '<script>' + scripts);
console.log('rendered', n, 'formulas');
