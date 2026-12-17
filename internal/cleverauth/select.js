(function () {
  var groups = document.querySelectorAll("fieldset.field");
  var orgBoxes = document.querySelectorAll('input[type="checkbox"][name="org"]');

  function anyChecked(boxes) {
    return Array.prototype.some.call(boxes, function (box) { return box.checked; });
  }

  // Choosing a box makes the group "Only these": All is disabled while a box is ticked.
  groups.forEach(function (group) {
    var everything = group.querySelector('input[type="radio"][value="all"]');
    var restricted = group.querySelector('input[type="radio"][value="only"]');
    var boxes = group.querySelectorAll(".picks input[type=checkbox]");
    if (!everything || !restricted || boxes.length === 0) {
      return;
    }
    function sync() {
      var ticked = anyChecked(boxes);
      everything.disabled = ticked;
      if (ticked) {
        restricted.checked = true;
      }
    }
    boxes.forEach(function (box) { box.addEventListener("change", sync); });
    sync();
  });

  // Deleting needs read-write access: the box is disabled and unticked while Read-only is chosen.
  var deleteBox = document.querySelector('input[type="checkbox"][name="delete"]');
  var accessRadios = document.querySelectorAll('input[type="radio"][name="access"]');
  function syncDelete() {
    var readWrite = document.querySelector('input[type="radio"][name="access"][value="write"]');
    if (!deleteBox || !readWrite) {
      return;
    }
    deleteBox.disabled = !readWrite.checked;
    if (!readWrite.checked) {
      deleteBox.checked = false;
    }
  }
  accessRadios.forEach(function (radio) { radio.addEventListener("change", syncDelete); });
  syncDelete();

  // Under "Only these" organisations, the resources of an unticked organisation are disabled and unticked.
  var orgRestricted = document.querySelector('input[type="radio"][name="org_mode"][value="only"]');
  function syncResources() {
    var limited = orgRestricted && orgRestricted.checked;
    var allowed = {};
    orgBoxes.forEach(function (box) { if (box.checked) { allowed[box.value] = true; } });
    document.querySelectorAll("[data-org]").forEach(function (item) {
      var forbidden = limited && !allowed[item.getAttribute("data-org")];
      item.querySelectorAll("input[type=checkbox]").forEach(function (box) {
        box.disabled = forbidden;
        if (forbidden) {
          box.checked = false;
        }
      });
    });
    var resourceBoxes = document.querySelectorAll('input[name="app"], input[name="addon"]');
    var resourceAll = document.querySelector('input[type="radio"][name="resource_mode"][value="all"]');
    if (resourceAll) {
      resourceAll.disabled = anyChecked(resourceBoxes);
    }
  }
  orgBoxes.forEach(function (box) { box.addEventListener("change", syncResources); });
  document.querySelectorAll('input[name="org_mode"]').forEach(function (radio) {
    radio.addEventListener("change", syncResources);
  });
  syncResources();
})();
