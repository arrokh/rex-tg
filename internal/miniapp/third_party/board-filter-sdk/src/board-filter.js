import * as radioGroup from "@zag-js/radio-group";
import { VanillaMachine, normalizeProps, spreadProps } from "@zag-js/vanilla";

export function mount(root, label, options) {
  var machine = new VanillaMachine(radioGroup.machine, {
    id: options.id,
    defaultValue: options.value,
    orientation: "horizontal",
    onValueChange: function (details) { options.onChange(details.value); }
  });
  var api = radioGroup.connect(machine.service, normalizeProps);
  var cleanups = new Map();
  var nodes = [];
  function apply(node, props) { cleanups.set(node, spreadProps(node, props, options.id)); }

  apply(label, api.getLabelProps());
  apply(root, api.getRootProps());
  root.setAttribute("aria-label", label.textContent);
  options.items.forEach(function (choice) {
    var item = document.createElement("label");
    var input = document.createElement("input");
    var control = document.createElement("span");
    var text = document.createElement("span");
    nodes.push({ item: item, input: input, control: control, text: text, value: choice.value });
    apply(item, api.getItemProps({ value: choice.value }));
    apply(input, api.getItemHiddenInputProps({ value: choice.value }));
    apply(control, api.getItemControlProps({ value: choice.value }));
    apply(text, api.getItemTextProps({ value: choice.value }));
    item.className = "board-filter-item";
    control.className = "board-filter-dot";
    text.textContent = choice.label;
    item.appendChild(input);
    item.appendChild(control);
    item.appendChild(text);
    root.appendChild(item);
  });
  function render() {
    apply(label, api.getLabelProps());
    apply(root, api.getRootProps());
    nodes.forEach(function (node) {
      var props = { value: node.value };
      apply(node.item, api.getItemProps(props));
      apply(node.input, api.getItemHiddenInputProps(props));
      apply(node.control, api.getItemControlProps(props));
      apply(node.text, api.getItemTextProps(props));
    });
  }
  function onKeyDown(event) {
    if (event.defaultPrevented) { return; }
    var current = nodes.findIndex(function (node) { return node.input === event.target; });
    if (current < 0) { return; }
    var next = current;
    if (event.key === "ArrowRight") { next = (current + 1) % nodes.length; }
    else if (event.key === "ArrowLeft") { next = (current + nodes.length - 1) % nodes.length; }
    else if (event.key === "Home") { next = 0; }
    else if (event.key === "End") { next = nodes.length - 1; }
    else { return; }
    event.preventDefault();
    nodes[next].input.focus();
    api.setValue(nodes[next].value);
  }
  var unsubscribe = machine.subscribe(render);
  root.addEventListener("keydown", onKeyDown);
  machine.start();

  return function destroy() {
    unsubscribe();
    root.removeEventListener("keydown", onKeyDown);
    cleanups.forEach(function (cleanup) { cleanup(); });
    machine.stop();
  };
}
