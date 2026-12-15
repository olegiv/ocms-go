# Header and Footer Scripts examples

Enable **snippets** in **Admin → Modules** and confirm with your current administrator password. The examples use plain HTML, CSS and JavaScript and work with the Default, Developer and Starter themes. Keep page HTML sanitizing enabled.

## Site-wide code highlighting

1. Open **Admin → Header and Footer Scripts** (`/admin/snippets`).
2. Paste all of [code-highlighting/head.html](code-highlighting/head.html) into **Head** and all of [code-highlighting/footer.html](code-highlighting/footer.html) into **Footer**. Save the settings. If the fields already contain snippets, keep a copy and append these fragments.
3. Open a published page with a code block. Go keywords should be colored, and the **Copy** button above the block should change to **Copied** when clicked on HTTPS or localhost. Paste into a text editor to check the result. **Copy failed** means the browser could not write to the clipboard.

The JavaScript and the GitHub color theme load from a pinned jsDelivr release with Subresource Integrity (SRI) and `crossorigin="anonymous"`. oCMS adds the stylesheet's origin to `style-src` for responses that include it. The server adds a fresh response nonce to every snippet script, including the external one. The Copy button uses `addEventListener` because production CSP blocks inline handlers such as `onclick`.

## Page-specific table of contents

1. Open a long article in **Admin → Pages → Edit** and expand **Header and Footer Scripts** in the page editor.
2. Paste all of [table-of-contents/head.html](table-of-contents/head.html) into **Head** and all of [table-of-contents/footer.html](table-of-contents/footer.html) into **Footer**. Save the page.
3. Open the published article. A **Contents** box should appear immediately before the first section heading. Follow an entry to jump to its heading. The box appears only on the page where you install the snippet and requires at least two non-empty `h2` or `h3` headings.

Check the browser console on both public pages. It should show no CSP violations, integrity errors or JavaScript errors. The Network tab should show successful requests for both pinned assets.

## Sample page body

Create a Page, open **Source code** in the body editor, paste the HTML below and publish. The Go block uses the markup produced by the editor's **Code sample** tool when you select **Go**. Install the site and page snippets in their separate fields to try both examples on this page.

```html
<p>This guide shows how to run a small Go program.</p>
<h2>Write the program</h2>
<p>Save the example as <code>main.go</code>.</p>
<pre class="language-go"><code>package main

import "fmt"

func main() {
    fmt.Println("Hello, oCMS!")
}</code></pre>
<h3>Run the program</h3>
<p>In the same directory, run <code>go run main.go</code>.</p>
<h2>Check the output</h2>
<p>The program prints <samp>Hello, oCMS!</samp>.</p>
```

## Remove the examples

Delete the pasted fragments from the two site fields and the two fields in the article editor. Save each form. To suspend all snippets immediately, turn off **snippets** in **Admin → Modules**. This keeps the saved fragments for reactivation.
