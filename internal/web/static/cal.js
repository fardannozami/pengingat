// Menyobek lembar teratas, lalu menaruhnya kembali di tumpukan paling bawah.
const stack = document.getElementById("cal");
stack.addEventListener("click", () => {
  const top = stack.querySelector(".sheet:not(.torn)");
  if (!top || stack.querySelector(".torn")) return;
  top.classList.add("torn");
  setTimeout(() => {
    top.classList.remove("torn");
    stack.append(top);
  }, 320);
});
