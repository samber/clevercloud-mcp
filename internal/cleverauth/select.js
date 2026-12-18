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

  // Deleting and putting need read-write access: their boxes are disabled and unticked while Read-only is chosen.
  var writeBoxes = document.querySelectorAll('input[type="checkbox"][name="delete"], input[type="checkbox"][name="s3_write"]');
  var accessRadios = document.querySelectorAll('input[type="radio"][name="access"]');
  function syncWrites() {
    var readWrite = document.querySelector('input[type="radio"][name="access"][value="write"]');
    if (!readWrite) {
      return;
    }
    writeBoxes.forEach(function (box) {
      box.disabled = !readWrite.checked;
      if (!readWrite.checked) {
        box.checked = false;
      }
    });
  }
  accessRadios.forEach(function (radio) { radio.addEventListener("change", syncWrites); });
  syncWrites();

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
