# Stack explorer architecture

Dispatch serves the viewer in a same-origin frame so its document, styles and keyboard handlers belong to the diagram.
The parent owns project access, artifact reads and browser history.
A versioned message protocol passes the compressed page data to the frame and the view address back to Dispatch.
The frame requests compressed source files when a reader opens code and keeps the decoded files for that visit.

The viewer uses layouts carried in the page data and loads ELK when it needs to compute a layout in the browser.
The Dispatch web build supplies the viewer's styles and fonts.
